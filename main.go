package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/schollz/progressbar/v3"
)

const (
	apiURL           = "https://api.groq.com/openai/v1/audio/transcriptions"
	whisperModel     = "whisper-large-v3-turbo"
	defaultWorkers   = 1
	maxWorkers       = 25
	configFile       = "config.json"
	responseFormat   = "json"
	maxFileSizeBytes = 25 * 1024 * 1024 // 25 MB Groq limit
	maxRetries       = 3
	defaultRetryWait = 5 * time.Second
	chunkDurationSec = 120 // 2-minute chunks for splitting (ensures <25MB even at high bitrates)
)

// Job represents a transcription job
type Job struct {
	FilePath string
	Index    int
}

// Result represents the outcome of a transcription job
type Result struct {
	FilePath string
	Success  bool
	Error    error
}

// Statistics tracks processing metrics
type Statistics struct {
	Total     int
	Processed int32
	Success   int32
	Failed    int32
	Skipped   int32
	Split     int32 // Files that needed splitting
	Retries   int32 // Total retry attempts
	StartTime time.Time
	mu        sync.Mutex
}

// Config represents the application configuration
type Config struct {
	APIKey string `json:"api_key"`
}

// GroqResponse represents the JSON response from Groq API
type GroqResponse struct {
	Text string `json:"text"`
}

// RateLimiter provides global rate limiting across all workers
type RateLimiter struct {
	mu             sync.RWMutex
	pausedUntil    time.Time
	quotaExhausted bool // Signal to stop all workers when hourly quota is exhausted
}

// Pause sets a global pause until the specified duration has elapsed
// If already paused until a later time, the later time is kept
func (r *RateLimiter) Pause(duration time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	newPause := time.Now().Add(duration)
	if newPause.After(r.pausedUntil) {
		r.pausedUntil = newPause
		fmt.Printf("\n[RATE LIMIT] All workers paused for %v\n", duration.Round(time.Second))
	}
}

// Wait blocks until any global pause has elapsed
func (r *RateLimiter) Wait() {
	r.mu.RLock()
	pauseEnd := r.pausedUntil
	r.mu.RUnlock()

	if time.Now().Before(pauseEnd) {
		waitTime := time.Until(pauseEnd)
		fmt.Printf("[RATE LIMIT] Waiting %v before next request...\n", waitTime.Round(time.Second))
		time.Sleep(waitTime)
	}
}

// IsQuotaExhausted returns true if the hourly API quota has been exhausted
func (r *RateLimiter) IsQuotaExhausted() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.quotaExhausted
}

// SetQuotaExhausted signals that the hourly API quota has been exhausted
func (r *RateLimiter) SetQuotaExhausted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.quotaExhausted = true
}

func main() {
	// Parse command-line arguments
	dirPath, workers, limit, err := parseArgs()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		printUsage()
		os.Exit(1)
	}

	// Load configuration
	config, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
		fmt.Fprintf(os.Stderr, "Please ensure %s exists with your API key\n", configFile)
		os.Exit(1)
	}

	if config.APIKey == "" {
		fmt.Fprintf(os.Stderr, "Error: API key is not set in %s\n", configFile)
		os.Exit(1)
	}

	apiKey := config.APIKey

	// Initialize cleanup infrastructure
	globalRegistry = NewCleanupRegistry()
	globalCoordinator = NewShutdownCoordinator(globalRegistry)

	// Set up signal handling for graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt)

	go func() {
		<-sigChan
		fmt.Println("\n[SHUTDOWN] Received Ctrl+C, initiating graceful shutdown...")
		globalCoordinator.InitiateShutdown("signal received")

		// Wait for cleanup or second signal (force quit)
		select {
		case <-sigChan:
			fmt.Println("\n[SHUTDOWN] Force quit - exiting immediately")
			os.Exit(1)
		case <-globalRegistry.CleanupDone():
			// Cleanup completed normally
		}
	}()

	fmt.Printf("Groq Whisper Transcriber\n")
	fmt.Printf("========================\n\n")

	// Discover MP3 files
	fmt.Printf("Scanning directory: %s\n", dirPath)
	allMP3Files, err := discoverMP3Files(dirPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error scanning directory: %v\n", err)
		os.Exit(1)
	}

	if len(allMP3Files) == 0 {
		fmt.Println("No MP3 files found in the specified directory.")
		os.Exit(0)
	}

	fmt.Printf("Found %d MP3 file(s)\n", len(allMP3Files))

	// Filter files that need transcription
	stats := &Statistics{
		StartTime: time.Now(),
	}

	var filesToProcess []string
	for _, mp3File := range allMP3Files {
		if hasCorrespondingSRT(mp3File) {
			atomic.AddInt32(&stats.Skipped, 1)
			fmt.Printf("[SKIP] %s (SRT already exists)\n", mp3File)
		} else {
			filesToProcess = append(filesToProcess, mp3File)
		}
	}

	if len(filesToProcess) == 0 {
		fmt.Println("\nAll MP3 files already have corresponding SRT files. Nothing to process.")
		os.Exit(0)
	}

	// Apply limit if specified
	if limit > 0 && len(filesToProcess) > limit {
		fmt.Printf("\n%d file(s) need transcription, limiting to %d\n", len(filesToProcess), limit)
		filesToProcess = filesToProcess[:limit]
	} else {
		fmt.Printf("\n%d file(s) need transcription\n", len(filesToProcess))
	}

	stats.Total = len(filesToProcess)
	fmt.Printf("Starting %d worker(s)\n\n", workers)

	// Create overall progress bar with enhanced visuals and timing
	overallBar := progressbar.NewOptions(stats.Total,
		progressbar.OptionSetDescription("Transcribing"),
		progressbar.OptionSetWidth(50),
		progressbar.OptionShowCount(),
		progressbar.OptionShowIts(),
		progressbar.OptionSetItsString("files"),
		progressbar.OptionSetPredictTime(true),
		progressbar.OptionSetElapsedTime(true),
		progressbar.OptionSetTheme(progressbar.Theme{
			Saucer:        "█",
			SaucerHead:    "█",
			SaucerPadding: "░",
			BarStart:      "│",
			BarEnd:        "│",
		}),
		progressbar.OptionThrottle(65*time.Millisecond),
		progressbar.OptionOnCompletion(func() {
			fmt.Println()
		}),
	)

	// Create job and result channels
	jobs := make(chan Job, stats.Total)
	results := make(chan Result, stats.Total)

	// Create global rate limiter
	rateLimiter := &RateLimiter{}
	globalRateLimiter = rateLimiter // Set global reference for doTranscriptionRequest

	// Check ffmpeg availability for large file handling
	if err := checkFFmpeg(); err != nil {
		fmt.Printf("Warning: %v\n", err)
		fmt.Println("Large files (>25MB) will fail without ffmpeg installed.")
	}

	// Start worker pool with context for graceful shutdown
	ctx := globalCoordinator.Context()
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go worker(ctx, i+1, jobs, results, apiKey, stats, &wg, overallBar, rateLimiter, globalRegistry)
	}

	// Send jobs to workers
	for i, filePath := range filesToProcess {
		jobs <- Job{
			FilePath: filePath,
			Index:    i + 1,
		}
	}
	close(jobs)

	// Wait for workers with timeout on shutdown
	workersDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(workersDone)
	}()

	select {
	case <-workersDone:
		// Normal completion
	case <-ctx.Done():
		// Shutdown initiated, wait with timeout
		fmt.Println("[SHUTDOWN] Waiting for workers to finish (30s max)...")
		select {
		case <-workersDone:
			fmt.Println("[SHUTDOWN] All workers finished")
		case <-time.After(30 * time.Second):
			fmt.Println("[SHUTDOWN] Timeout waiting for workers - proceeding with cleanup")
		}
	}

	close(results)

	// Collect results
	for result := range results {
		if result.Success {
			atomic.AddInt32(&stats.Success, 1)
		} else {
			atomic.AddInt32(&stats.Failed, 1)
		}
	}

	// Perform cleanup of any orphaned files
	globalRegistry.PerformCleanup()

	// Check if we exited due to quota exhaustion
	if rateLimiter.IsQuotaExhausted() {
		fmt.Println("\n" + strings.Repeat("=", 50))
		fmt.Println("[QUOTA EXHAUSTED] Groq API hourly limit reached!")
		fmt.Println("The program has stopped to avoid wasting time on failed requests.")
		fmt.Println("Please wait until the next hour to continue processing.")
		fmt.Println(strings.Repeat("=", 50))
	}

	// Print final summary
	printSummary(stats)
}

// parseArgs parses and validates command-line arguments
// Returns: dirPath, workers, limit (0 means no limit), error
func parseArgs() (string, int, int, error) {
	// Define flags
	workers := flag.Int("workers", defaultWorkers, fmt.Sprintf("Number of parallel workers (max: %d)", maxWorkers))
	flag.IntVar(workers, "w", defaultWorkers, "Number of parallel workers (shorthand)")

	limit := flag.Int("limit", 0, "Maximum number of files to transcribe (0 = no limit)")
	flag.IntVar(limit, "l", 0, "Maximum number of files to transcribe (shorthand)")

	flag.Usage = printUsage
	flag.Parse()

	// Get positional argument (directory)
	args := flag.Args()
	if len(args) < 1 {
		return "", 0, 0, fmt.Errorf("missing required argument: directory path")
	}

	dirPath := args[0]

	// Check if directory exists
	info, err := os.Stat(dirPath)
	if err != nil {
		return "", 0, 0, fmt.Errorf("invalid directory path: %v", err)
	}
	if !info.IsDir() {
		return "", 0, 0, fmt.Errorf("path is not a directory: %s", dirPath)
	}

	// Validate worker count
	if *workers < 1 {
		return "", 0, 0, fmt.Errorf("worker count must be at least 1")
	}
	if *workers > maxWorkers {
		return "", 0, 0, fmt.Errorf("worker count cannot exceed %d", maxWorkers)
	}

	// Validate limit
	if *limit < 0 {
		return "", 0, 0, fmt.Errorf("limit cannot be negative")
	}

	return dirPath, *workers, *limit, nil
}

// printUsage prints usage information
func printUsage() {
	fmt.Println("Usage: groq-transcriber [flags] <directory>")
	fmt.Println()
	fmt.Println("Arguments:")
	fmt.Println("  directory    Directory to recursively search for MP3 files")
	fmt.Println()
	fmt.Println("Flags:")
	fmt.Printf("  -w, -workers int    Number of parallel workers (default: %d, max: %d)\n", defaultWorkers, maxWorkers)
	fmt.Println("  -l, -limit int      Maximum files to transcribe (default: 0 = no limit)")
	fmt.Println()
	fmt.Printf("Configuration:\n")
	fmt.Printf("  Requires %s file with your Groq API key\n", configFile)
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  groq-transcriber C:\\Audio")
	fmt.Println("  groq-transcriber -w 5 C:\\Audio")
	fmt.Println("  groq-transcriber -l 10 -w 3 C:\\Audio    # Process max 10 files with 3 workers")
}

// loadConfig loads the configuration from the config file
func loadConfig() (*Config, error) {
	// Get the executable directory
	exePath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("failed to get executable path: %v", err)
	}
	exeDir := filepath.Dir(exePath)
	configPath := filepath.Join(exeDir, configFile)

	// Check if config file exists
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		// Try current working directory as fallback
		configPath = configFile
		if _, err := os.Stat(configPath); os.IsNotExist(err) {
			return nil, fmt.Errorf("config file not found (looked in executable directory and current directory)")
		}
	}

	// Read config file
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %v", err)
	}

	// Parse JSON
	var config Config
	err = json.Unmarshal(data, &config)
	if err != nil {
		return nil, fmt.Errorf("failed to parse config file: %v", err)
	}

	return &config, nil
}

// discoverMP3Files recursively finds all MP3 files in a directory
func discoverMP3Files(rootPath string) ([]string, error) {
	var mp3Files []string

	err := filepath.Walk(rootPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if !info.IsDir() && strings.ToLower(filepath.Ext(path)) == ".mp3" {
			mp3Files = append(mp3Files, path)
		}

		return nil
	})

	return mp3Files, err
}

// hasCorrespondingSRT checks if an SRT file exists for the given MP3 file
func hasCorrespondingSRT(mp3Path string) bool {
	srtPath := strings.TrimSuffix(mp3Path, filepath.Ext(mp3Path)) + ".srt"
	_, err := os.Stat(srtPath)
	return err == nil
}

// worker processes transcription jobs with context-aware shutdown
func worker(ctx context.Context, id int, jobs <-chan Job, results chan<- Result, apiKey string, stats *Statistics, wg *sync.WaitGroup, overallBar *progressbar.ProgressBar, rateLimiter *RateLimiter, registry *CleanupRegistry) {
	defer wg.Done()

	for {
		select {
		case <-ctx.Done():
			fmt.Printf("[Worker %d] Shutting down (context cancelled)\n", id)
			return
		case job, ok := <-jobs:
			if !ok {
				return // Channel closed, normal exit
			}

			// Check if quota is exhausted before processing
			if rateLimiter.IsQuotaExhausted() {
				// Stop processing - quota exhausted
				return
			}

			// Update worker-specific status
			fmt.Printf("[Worker %d] Processing (%d/%d): %s\n", id, job.Index, stats.Total, filepath.Base(job.FilePath))

			srtContent, err := transcribeWithGroq(ctx, job.FilePath, apiKey, rateLimiter, stats, registry)
			if err != nil {
				// Check if error was due to context cancellation
				if ctx.Err() != nil {
					fmt.Printf("[Worker %d] Cancelled during transcription\n", id)
					return
				}
				fmt.Fprintf(os.Stderr, "[Worker %d] ERROR: Failed to transcribe %s: %v\n", id, filepath.Base(job.FilePath), err)
				results <- Result{FilePath: job.FilePath, Success: false, Error: err}
				atomic.AddInt32(&stats.Processed, 1)
				overallBar.Add(1)
				continue
			}

			// Save SRT file with atomic write
			srtPath := strings.TrimSuffix(job.FilePath, filepath.Ext(job.FilePath)) + ".srt"
			err = saveSRTSafe(ctx, srtPath, srtContent, registry)
			if err != nil {
				if ctx.Err() != nil {
					fmt.Printf("[Worker %d] Cancelled during SRT save\n", id)
					return
				}
				fmt.Fprintf(os.Stderr, "[Worker %d] ERROR: Failed to save SRT for %s: %v\n", id, filepath.Base(job.FilePath), err)
				results <- Result{FilePath: job.FilePath, Success: false, Error: err}
				atomic.AddInt32(&stats.Processed, 1)
				overallBar.Add(1)
				continue
			}

			fmt.Printf("[Worker %d] SUCCESS: %s -> %s\n", id, filepath.Base(job.FilePath), filepath.Base(srtPath))
			results <- Result{FilePath: job.FilePath, Success: true}
			atomic.AddInt32(&stats.Processed, 1)
			overallBar.Add(1)
		}
	}
}

// parseRetryAfter extracts the retry delay from a 429 response
// Looks for patterns like "try again in 1.269s" or "retry in 30 seconds"
func parseRetryAfter(resp *http.Response, body []byte) time.Duration {
	// First, check Retry-After header
	if retryAfter := resp.Header.Get("Retry-After"); retryAfter != "" {
		if seconds, err := strconv.Atoi(retryAfter); err == nil {
			return time.Duration(seconds) * time.Second
		}
	}

	// Try to parse from JSON error body
	// Groq format: "try again in X.XXXs" or "try again in X seconds"
	bodyStr := string(body)

	// Pattern for decimal seconds like "1.269s"
	reDecimal := regexp.MustCompile(`try again in (\d+\.?\d*)s`)
	if matches := reDecimal.FindStringSubmatch(bodyStr); len(matches) > 1 {
		if seconds, err := strconv.ParseFloat(matches[1], 64); err == nil {
			// Add a small buffer to avoid racing the limit
			return time.Duration(seconds*1000+500) * time.Millisecond
		}
	}

	// Pattern for whole seconds like "30 seconds"
	reWhole := regexp.MustCompile(`try again in (\d+) seconds?`)
	if matches := reWhole.FindStringSubmatch(bodyStr); len(matches) > 1 {
		if seconds, err := strconv.Atoi(matches[1]); err == nil {
			return time.Duration(seconds+1) * time.Second
		}
	}

	return defaultRetryWait
}

// isQuotaExhausted checks if a 429 response indicates hourly quota exhaustion
// Groq error format: "Limit 400000, Used 399723, Requested 418"
// Returns true if Used is >= 99% of Limit (quota exhaustion vs brief rate limit)
func isQuotaExhausted(body []byte) bool {
	bodyStr := string(body)

	// Pattern to extract Limit and Used values
	re := regexp.MustCompile(`Limit (\d+), Used (\d+)`)
	matches := re.FindStringSubmatch(bodyStr)
	if len(matches) < 3 {
		return false
	}

	limit, err1 := strconv.Atoi(matches[1])
	used, err2 := strconv.Atoi(matches[2])
	if err1 != nil || err2 != nil || limit == 0 {
		return false
	}

	// If used is >= 99% of limit, consider quota exhausted
	usagePercent := float64(used) / float64(limit) * 100
	return usagePercent >= 99.0
}

// transcribeWithGroq uploads an MP3 file to the Groq API and returns the transcription text
// Handles large files by splitting them with ffmpeg, and implements rate limit handling
func transcribeWithGroq(ctx context.Context, filePath string, apiKey string, rateLimiter *RateLimiter, stats *Statistics, registry *CleanupRegistry) (string, error) {
	// Check context before starting
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	default:
	}

	// Check if file needs splitting
	needsSplit, err := needsSplitting(filePath)
	if err != nil {
		return "", fmt.Errorf("failed to check file size: %v", err)
	}

	if needsSplit {
		return transcribeLargeFile(ctx, filePath, apiKey, rateLimiter, stats, registry)
	}

	return transcribeSingleFile(ctx, filePath, apiKey, rateLimiter, stats)
}

// transcribeLargeFile handles files that exceed the API size limit by splitting them
func transcribeLargeFile(ctx context.Context, filePath string, apiKey string, rateLimiter *RateLimiter, stats *Statistics, registry *CleanupRegistry) (string, error) {
	fileSize, _ := getFileSizeBytes(filePath)
	fmt.Printf("  [SPLIT] File too large (%s), splitting with ffmpeg...\n", formatFileSize(fileSize))

	// Track that we're splitting a large file
	atomic.AddInt32(&stats.Split, 1)

	// Split the file into chunks (registry tracks them for cleanup on interrupt)
	chunks, err := splitAudioFile(filePath, chunkDurationSec, registry)
	if err != nil {
		return "", fmt.Errorf("failed to split file: %v", err)
	}
	defer cleanupChunks(chunks, registry)

	fmt.Printf("  [SPLIT] Created %d chunks, transcribing...\n", len(chunks))

	// Transcribe each chunk and combine results
	var transcriptions []string
	for i, chunk := range chunks {
		// Check context before each chunk
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		default:
		}

		fmt.Printf("  [SPLIT] Transcribing chunk %d/%d...\n", i+1, len(chunks))
		text, err := transcribeSingleFile(ctx, chunk, apiKey, rateLimiter, stats)
		if err != nil {
			return "", fmt.Errorf("failed to transcribe chunk %d: %v", i+1, err)
		}
		transcriptions = append(transcriptions, text)
	}

	// Combine all transcriptions with a space separator
	combined := strings.Join(transcriptions, " ")
	return combined, nil
}

// transcribeSingleFile transcribes a single file (must be under size limit)
func transcribeSingleFile(ctx context.Context, filePath string, apiKey string, rateLimiter *RateLimiter, stats *Statistics) (string, error) {
	var lastErr error

	for attempt := 1; attempt <= maxRetries; attempt++ {
		// Check context before each attempt
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		default:
		}

		// Wait for any global rate limit pause
		rateLimiter.Wait()

		result, err, shouldRetry := doTranscriptionRequest(ctx, filePath, apiKey)
		if err == nil {
			return result, nil
		}
		lastErr = err

		if !shouldRetry {
			break
		}

		// If rate limited, the pause was already set by doTranscriptionRequest
		// Track retry
		atomic.AddInt32(&stats.Retries, 1)

		if attempt < maxRetries {
			fmt.Printf("  [RETRY] Attempt %d/%d for %s\n", attempt, maxRetries, filepath.Base(filePath))
		}
	}

	return "", lastErr
}

// doTranscriptionRequest performs a single API request with context support
// Returns: (result, error, shouldRetry)
func doTranscriptionRequest(ctx context.Context, filePath string, apiKey string) (string, error, bool) {
	// Check context before starting
	select {
	case <-ctx.Done():
		return "", ctx.Err(), false
	default:
	}

	// Open the file
	file, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("failed to open file: %v", err), false
	}
	defer file.Close()

	// Create multipart form
	var requestBody bytes.Buffer
	writer := multipart.NewWriter(&requestBody)

	// Add file field
	part, err := writer.CreateFormFile("file", filepath.Base(filePath))
	if err != nil {
		return "", fmt.Errorf("failed to create form file: %v", err), false
	}
	_, err = io.Copy(part, file)
	if err != nil {
		return "", fmt.Errorf("failed to copy file: %v", err), false
	}

	// Add model field
	_ = writer.WriteField("model", whisperModel)

	// Add response_format field
	_ = writer.WriteField("response_format", responseFormat)

	err = writer.Close()
	if err != nil {
		return "", fmt.Errorf("failed to close writer: %v", err), false
	}

	// Create HTTP request with context for cancellation support
	req, err := http.NewRequestWithContext(ctx, "POST", apiURL, &requestBody)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %v", err), false
	}

	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "bearer "+apiKey)

	// Send request
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		// Check if error was due to context cancellation
		if ctx.Err() != nil {
			return "", ctx.Err(), false
		}
		return "", fmt.Errorf("failed to send request: %v", err), false
	}
	defer resp.Body.Close()

	// Read response
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %v", err), false
	}

	// Handle rate limiting (429)
	if resp.StatusCode == http.StatusTooManyRequests {
		// Check if this is quota exhaustion (hourly limit) vs brief rate limit
		if isQuotaExhausted(body) {
			globalRateLimiter.SetQuotaExhausted()
			return "", fmt.Errorf("API quota exhausted (hourly limit reached)"), false // Don't retry
		}

		waitDuration := parseRetryAfter(resp, body)
		// This will be picked up by the global rate limiter
		globalRateLimiter.Pause(waitDuration)
		return "", fmt.Errorf("rate limited (429)"), true // Signal retry
	}

	// Handle file too large (413) - shouldn't happen if splitting works
	if resp.StatusCode == http.StatusRequestEntityTooLarge {
		return "", fmt.Errorf("file rejected by API as too large (413)"), false
	}

	// Check for other HTTP errors
	if resp.StatusCode != http.StatusOK {
		var errorResp map[string]interface{}
		if json.Unmarshal(body, &errorResp) == nil {
			return "", fmt.Errorf("API error (status %d): %v", resp.StatusCode, errorResp), false
		}
		return "", fmt.Errorf("API error (status %d): %s", resp.StatusCode, string(body)), false
	}

	// Parse JSON response
	var groqResp GroqResponse
	err = json.Unmarshal(body, &groqResp)
	if err != nil {
		return "", fmt.Errorf("failed to parse response JSON: %v", err), false
	}

	return groqResp.Text, nil, false
}

// Global instances (used by doTranscriptionRequest and signal handler)
var globalRateLimiter *RateLimiter
var globalRegistry *CleanupRegistry
var globalCoordinator *ShutdownCoordinator

// saveSRT saves the SRT content to a file (simple version, kept for compatibility)
func saveSRT(filePath string, content string) error {
	return os.WriteFile(filePath, []byte(content), 0644)
}

// saveSRTSafe saves SRT content atomically using temp file + rename
// Registers the temp file with cleanup registry for interrupt handling
func saveSRTSafe(ctx context.Context, filePath string, content string, registry *CleanupRegistry) error {
	// Check context before starting
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	// Use temp file for atomic write
	tempPath := filePath + ".tmp"

	// Register temp file with cleanup registry
	if registry != nil {
		registry.RegisterPartialSRT(tempPath)
	}

	// Write to temp file
	err := os.WriteFile(tempPath, []byte(content), 0644)
	if err != nil {
		// Clean up temp file on error
		os.Remove(tempPath)
		if registry != nil {
			registry.UnregisterPartialSRT(tempPath)
		}
		return fmt.Errorf("failed to write temp file: %v", err)
	}

	// Check context before rename (point of no return)
	select {
	case <-ctx.Done():
		os.Remove(tempPath)
		if registry != nil {
			registry.UnregisterPartialSRT(tempPath)
		}
		return ctx.Err()
	default:
	}

	// Atomic rename
	err = os.Rename(tempPath, filePath)
	if err != nil {
		os.Remove(tempPath)
		if registry != nil {
			registry.UnregisterPartialSRT(tempPath)
		}
		return fmt.Errorf("failed to rename temp file: %v", err)
	}

	// Unregister temp file (it's been renamed to final)
	if registry != nil {
		registry.UnregisterPartialSRT(tempPath)
	}

	return nil
}

// printSummary prints the final processing summary
func printSummary(stats *Statistics) {
	elapsed := time.Since(stats.StartTime)

	fmt.Printf("\n")
	fmt.Printf("========================\n")
	fmt.Printf("Processing Complete\n")
	fmt.Printf("========================\n")
	fmt.Printf("Total files found:     %d\n", stats.Total+int(atomic.LoadInt32(&stats.Skipped)))
	fmt.Printf("Skipped (SRT exists):  %d\n", atomic.LoadInt32(&stats.Skipped))
	fmt.Printf("Processed:             %d\n", atomic.LoadInt32(&stats.Processed))
	fmt.Printf("  - Successful:        %d\n", atomic.LoadInt32(&stats.Success))
	fmt.Printf("  - Failed:            %d\n", atomic.LoadInt32(&stats.Failed))

	// Show split and retry stats if any occurred
	splitCount := atomic.LoadInt32(&stats.Split)
	retryCount := atomic.LoadInt32(&stats.Retries)
	if splitCount > 0 {
		fmt.Printf("  - Split (large):     %d\n", splitCount)
	}
	if retryCount > 0 {
		fmt.Printf("  - Rate limit retries:%d\n", retryCount)
	}

	fmt.Printf("Total time:            %s\n", elapsed.Round(time.Second))

	processed := atomic.LoadInt32(&stats.Processed)
	if stats.Total > 0 && elapsed > 0 && processed > 0 {
		avgTime := elapsed / time.Duration(processed)
		fmt.Printf("Average per file:      %s\n", avgTime.Round(time.Second))
	}
	fmt.Printf("========================\n")
}
