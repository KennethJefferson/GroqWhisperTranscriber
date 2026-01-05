# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Groq Whisper Transcriber is a concurrent Go CLI application that automatically transcribes MP3 files to SRT format using Groq's Whisper API. The application uses a synchronous API workflow with visual progress bars for real-time feedback, designed for batch processing with configurable concurrency.

## Build and Run Commands

**Build executable:**
```bash
go build -o groq-transcriber.exe
```

**Run directly:**
```bash
go run main.go [flags] <directory>
```

**Example usage:**
```bash
# Single worker (sequential processing)
groq-transcriber.exe C:\Audio

# 5 concurrent workers
groq-transcriber.exe -w 5 C:\Audio

# Limit to first 10 files with 3 workers
groq-transcriber.exe -l 10 -w 3 C:\Audio

# Current directory with 10 workers
groq-transcriber.exe -w 10 .
```

**Flags:**
- `-w`, `-workers` - Number of parallel workers (default: 1, max: 25)
- `-l`, `-limit` - Maximum files to transcribe (0 = no limit)

## Configuration

The application requires a `config.json` file containing the Groq API key. The config loader follows this search order:
1. Executable's directory (using `os.Executable()`)
2. Current working directory (fallback)

Config format:
```json
{
  "api_key": "your_groq_api_key_here"
}
```

## Architecture

### API Workflow

Groq uses a **synchronous workflow** similar to LemonFox:

1. **Single Request** → `POST /openai/v1/audio/transcriptions`
   - Upload MP3 file using multipart/form-data
   - Specify model and response format
   - Receive transcription immediately in JSON response
   - Extract `text` field and save as .srt file

### Core Concurrency Pattern

The application implements a **worker pool pattern** identical to LemonFox/Replicate transcribers:

1. **Job Queue**: Buffered channel (`jobs`) that holds transcription tasks
2. **Result Collector**: Buffered channel (`results`) that collects outcomes
3. **Worker Pool**: Fixed number of goroutines (1-25) processing jobs concurrently
4. **Statistics Tracker**: Thread-safe atomic counters for real-time metrics
5. **Progress Bar**: Visual progress tracking using `github.com/schollz/progressbar/v3`

### Processing Flow

```
Discovery → Filtering → Job Creation → Worker Pool → Results Collection → Summary
                                            ↓
                                   Upload → Extract → Save
```

1. **Discovery** (`discoverMP3Files`): Recursively walks directory tree using `filepath.Walk` to find all `.mp3` files
2. **Filtering** (`hasCorrespondingSRT`): Checks for existing `.srt` files to skip already-processed audio
3. **Job Distribution**: Main goroutine pushes jobs to channel, then closes it
4. **Concurrent Processing**: Workers pull jobs from channel until exhausted
5. **Result Aggregation**: Results channel collects outcomes after `wg.Wait()`

### Key Functions

**Main Workflow:**
- `worker()` (main.go:419): Core worker goroutine that processes jobs from channel
- `transcribeWithGroq()` (main.go:537): Handles API request and response parsing

**API Integration:**
- `transcribeWithGroq()` (main.go:537): Uploads file to Groq via multipart/form-data and parses JSON response

**CLI Parsing:**
- `parseArgs()` (main.go:310): Flag-based argument parsing with `-w`/`-workers` and `-l`/`-limit` flags
- `printUsage()` (main.go:362): Displays usage information with examples

**Utilities:**
- `loadConfig()` (main.go:382): Two-stage config file lookup (executable dir, then CWD)
- `printSummary()` (main.go:812): Displays final statistics with elapsed time and success/failure counts

### Thread Safety

The `Statistics` struct uses `atomic.AddInt32()` and `atomic.LoadInt32()` for counters to avoid mutex overhead. The progress bar library is also thread-safe, allowing multiple workers to update it concurrently.

### Progress Bar Implementation

**Overall Progress Bar:**
- Tracks total files processed with enhanced visual feedback
- **Width**: 50 characters (increased for better resolution)
- **Theme**: Unicode blocks (`█` filled, `░` empty) with `│` borders
- **Information Display**:
  - Count: X/Y format with percentage
  - Speed: Files per second (e.g., "1.2 files/s")
  - Elapsed time: Shows running time (e.g., "00:05")
  - ETA: Predicts completion time (e.g., "< 00:05")
- **Update Rate**: 65ms throttle for smooth updates
- Updates atomically as workers complete files
- Single dynamic line that updates in place

**Example Output:**
```
Transcribing │████████████████████░░░░░░░░░░│ 5/10 (50%) [1.2 files/s] [00:05 < 00:05]
```

**Per-Worker Status:**
- Each worker prints status messages to stdout
- Format: `[Worker X] Processing (Y/Z): filename.mp3`
- Success/error messages with worker ID for debugging

### API Specifics

**Authentication:**
- Header: `Authorization: bearer <api_key>` (lowercase "bearer")

**Endpoint:**
- URL: `https://api.groq.com/openai/v1/audio/transcriptions`

**Model:**
- Model: `whisper-large-v3-turbo` (optimized for speed)

**Request Parameters:**
```go
// Multipart form fields:
- file: MP3 binary data
- model: "whisper-large-v3-turbo"
- response_format: "json"
```

**Response Structure:**
```json
{
  "text": "Transcription text here..."
}
```

**Output Format:**
- The `text` field contains plain transcription text (no timestamps)
- Saved with `.srt` extension for compatibility
- Not true SRT format (no timing markers), just plain text

## Constants and Limits

- Default workers: 1
- Maximum workers: 25 (hardcoded limit in `maxWorkers`)
- API timeout: 10 minutes per file
- Response format: JSON only (extract text field)
- Model: whisper-large-v3-turbo (fixed)
- File size limits: 25 MB (free tier) or 100 MB (dev tier)
- Supported formats: MP3, MP4, MPEG, MPGA, M4A, WAV, WebM

## Output Format

The application generates SRT files with the same base filename as the input MP3 file (e.g., `episode.mp3` → `episode.srt`).

**Important Note**: Since Groq's API doesn't provide SRT format with timestamps directly, the output files contain plain transcription text with `.srt` extension. If true SRT format with timestamps is needed, use the `verbose_json` response format and implement conversion logic.

## Large File Handling (FFmpeg Splitting)

Files exceeding 25MB are automatically split using ffmpeg:

1. **Detection**: Pre-flight size check before API call
2. **Splitting**: `ffmpeg -f segment -segment_time 120 -c copy` (2-minute chunks, no re-encoding)
3. **Transcription**: Each chunk transcribed separately
4. **Combination**: Results joined with space separator
5. **Cleanup**: Temporary `.chunk_XXX.mp3` files removed after processing

**Requirements**: ffmpeg must be installed and in PATH. The app warns at startup if ffmpeg is missing.

**File locations**: Chunks are created in same directory as source file with pattern `filename.chunk_000.mp3`.

**Special Character Handling**: Filenames with special glob characters (e.g., `[HOL]`) are handled correctly using `os.ReadDir` with manual prefix/suffix matching instead of `filepath.Glob`.

## Graceful Shutdown

The application implements production-grade graceful shutdown to prevent orphaned temporary files:

### Trigger Events
- **Ctrl+C (SIGINT)**: First signal initiates graceful shutdown; second signal forces immediate exit
- **API Quota Exhaustion**: Automatically triggers graceful shutdown when hourly limit reached

### Cleanup Infrastructure

**CleanupRegistry** (`cleanup.go`):
```go
type CleanupRegistry struct {
    mu             sync.RWMutex
    chunkFiles     map[string]struct{}  // Tracks temporary chunk files
    partialSRTs    map[string]struct{}  // Tracks temp SRT files (.srt.tmp)
    cleanupStarted atomic.Bool          // Prevents duplicate cleanup
    cleanupDone    chan struct{}        // Signals cleanup completion
}
```

**ShutdownCoordinator** (`cleanup.go`):
```go
type ShutdownCoordinator struct {
    ctx          context.Context
    cancel       context.CancelFunc
    registry     *CleanupRegistry
    shutdownOnce sync.Once
    reason       string
}
```

### Shutdown Flow
1. Signal received → `InitiateShutdown()` called
2. Context cancelled → All workers check `ctx.Done()` at job boundaries
3. Workers complete current file or exit gracefully
4. `PerformCleanup()` removes all tracked temporary files (30s timeout)
5. Application exits with summary statistics

### Atomic SRT Writes
SRT files are written atomically using temp file + rename pattern:
1. Write to `filename.srt.tmp`
2. Register temp file with cleanup registry
3. Rename to `filename.srt` on success
4. Temp file cleaned up on shutdown if incomplete

### Double-Signal Support
- First Ctrl+C: Graceful shutdown with cleanup
- Second Ctrl+C: Force quit (skip cleanup)

## Rate Limit Handling

The application handles Groq's rate limits (HTTP 429) with global worker coordination:

1. **Detection**: Parse `Retry-After` header or error message ("try again in X.XXXs")
2. **Global Pause**: When ANY worker hits 429, ALL workers pause
3. **Retry**: Up to 3 attempts per file with automatic backoff
4. **Statistics**: Retry count tracked and displayed in summary

**Rate Limiter Pattern**:
```go
type RateLimiter struct {
    mu             sync.RWMutex
    pausedUntil    time.Time
    quotaExhausted bool
}
```

Workers call `rateLimiter.Wait()` before each API request, preventing thundering herd.

## Quota Exhaustion Handling

When the hourly API quota is exhausted (400,000 audio seconds), the application exits gracefully:

1. **Detection**: Parse 429 response for "Limit X, Used Y" pattern
2. **Threshold**: Quota considered exhausted when usage >= 99% of limit
3. **Signal**: `SetQuotaExhausted()` sets flag checked by all workers
4. **Early Exit**: Workers check `IsQuotaExhausted()` before each job and exit loop if true
5. **User Notification**: Clear message displayed before final statistics

**Detection Logic**:
```go
func isQuotaExhausted(body []byte) bool {
    // Parse "Limit 400000, Used 399723" from error body
    // Return true if usage >= 99% of limit
}
```

**Exit Behavior**:
- All workers stop processing new jobs immediately
- Jobs already in progress complete normally
- Full statistics displayed (successes, failures, retries)
- Clear message indicates quota exhaustion as exit reason
- User advised to wait until next hour to continue

## Error Handling Philosophy

- Non-blocking: Failed transcriptions don't stop other workers
- Verbose logging: All errors written to `stderr` with worker ID and filename
- Final summary: Complete statistics including success/failure counts
- Graceful degradation: Missing config files provide helpful troubleshooting messages
- API error details: Status codes and response bodies logged for debugging
- Large file handling: Falls back gracefully if ffmpeg not available
- Rate limit resilience: Automatic retry with parsed delay times

## Dependencies

- **Go Standard Library**: `encoding/json`, `net/http`, `os`, `path/filepath`, `sync`, `time`, `regexp`
- **github.com/schollz/progressbar/v3**: Visual progress bar library
- **External**: ffmpeg (optional, required for large file splitting)

## Differences from Other Transcribers

| Aspect | LemonFox | Replicate | **Groq** |
|--------|----------|-----------|----------|
| API Workflow | Synchronous | Async (3-phase) | **Synchronous** |
| Auth Header | Bearer | Token | **bearer (lowercase)** |
| Response | Plain SRT text | JSON with polling | **JSON (extract text)** |
| Output Format | True SRT | True SRT | **Plain text as .srt** |
| Progress Bars | Text only | Text only | **Unicode blocks + speed/ETA** |
| Verbose Flag | No | Yes | **No** |
| Model | Fixed API model | Whisper version ID | **whisper-large-v3-turbo** |

## Development Notes

- The application is most similar to LemonFoxWhisperTranscriber in structure
- Main difference is API endpoint, model parameter, and JSON response parsing
- Progress bar adds visual feedback without changing core logic
- Output is plain text (not true SRT with timestamps) due to Groq API limitations
- For true SRT output, modify to use `response_format: "verbose_json"` and implement timestamp conversion

## Documentation

- **README.md**: Project overview, quick start, and feature summary
- **Usage.md**: Comprehensive usage guide with all flags, examples, and troubleshooting
- **Changelog.md**: Version history following [Keep a Changelog](https://keepachangelog.com/) format
- **CLAUDE.md**: This file - development documentation for Claude Code

## Version

Current version: **1.1.0** (see [Changelog.md](Changelog.md) for history)
