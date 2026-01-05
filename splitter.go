package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// checkFFmpeg verifies that ffmpeg is available in PATH
func checkFFmpeg() error {
	_, err := exec.LookPath("ffmpeg")
	if err != nil {
		return fmt.Errorf("ffmpeg not found in PATH: %v", err)
	}
	return nil
}

// getFileSizeBytes returns the size of a file in bytes
func getFileSizeBytes(filePath string) (int64, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return 0, fmt.Errorf("failed to stat file: %v", err)
	}
	return info.Size(), nil
}

// needsSplitting checks if a file exceeds the maximum allowed size
func needsSplitting(filePath string) (bool, error) {
	size, err := getFileSizeBytes(filePath)
	if err != nil {
		return false, err
	}
	return size > maxFileSizeBytes, nil
}

// splitAudioFile splits an MP3 file into chunks using ffmpeg
// Returns a slice of paths to the temporary chunk files
// If registry is provided, chunks are registered for cleanup on shutdown
func splitAudioFile(filePath string, chunkDurationSec int, registry *CleanupRegistry) ([]string, error) {
	// Check ffmpeg availability
	if err := checkFFmpeg(); err != nil {
		return nil, err
	}

	// Get the directory and base name for output files
	dir := filepath.Dir(filePath)
	baseName := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))

	// Create output pattern for chunks
	// Using .chunk_XXX.mp3 suffix to avoid conflicts with existing files
	outputPattern := filepath.Join(dir, baseName+".chunk_%03d.mp3")

	// Run ffmpeg to split the file
	// -i: input file
	// -f segment: use segment muxer
	// -segment_time: duration of each segment in seconds
	// -c copy: copy without re-encoding (fast)
	// -reset_timestamps 1: reset timestamps for each segment
	cmd := exec.Command("ffmpeg",
		"-i", filePath,
		"-f", "segment",
		"-segment_time", fmt.Sprintf("%d", chunkDurationSec),
		"-c", "copy",
		"-reset_timestamps", "1",
		"-y", // Overwrite output files
		outputPattern,
	)

	// Capture stderr for error messages
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg failed: %v\nOutput: %s", err, string(output))
	}

	// Find all generated chunk files
	chunks, err := findChunkFiles(dir, baseName)
	if err != nil {
		return nil, fmt.Errorf("failed to find chunk files: %v", err)
	}

	if len(chunks) == 0 {
		return nil, fmt.Errorf("ffmpeg produced no chunk files")
	}

	// Validate chunk sizes - warn if any exceed the limit
	for _, chunk := range chunks {
		size, err := getFileSizeBytes(chunk)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  [SPLIT] Warning: could not check size of %s: %v\n", filepath.Base(chunk), err)
			continue
		}
		if size > maxFileSizeBytes {
			fmt.Fprintf(os.Stderr, "  [SPLIT] Warning: chunk %s is %s (exceeds 25MB limit)\n",
				filepath.Base(chunk), formatFileSize(size))
		}
	}

	// Register chunks with cleanup registry for shutdown cleanup
	if registry != nil {
		for _, chunk := range chunks {
			registry.RegisterChunk(chunk)
		}
	}

	return chunks, nil
}

// findChunkFiles finds all chunk files for a given base name
// Uses os.ReadDir instead of filepath.Glob to handle special characters
// like brackets in filenames (e.g., "[HOL]") which cause glob syntax errors
func findChunkFiles(dir, baseName string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	// Match files with pattern: baseName.chunk_XXX.mp3
	prefix := baseName + ".chunk_"
	suffix := ".mp3"

	var matches []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, suffix) {
			matches = append(matches, filepath.Join(dir, name))
		}
	}

	// Sort to ensure chunks are in order (chunk_000, chunk_001, etc.)
	sort.Strings(matches)
	return matches, nil
}

// cleanupChunks removes temporary chunk files and unregisters them from the registry
func cleanupChunks(chunks []string, registry *CleanupRegistry) {
	for _, chunk := range chunks {
		// Unregister from cleanup registry first
		if registry != nil {
			registry.UnregisterChunk(chunk)
		}
		if err := os.Remove(chunk); err != nil {
			// Log but don't fail - these are temp files
			fmt.Fprintf(os.Stderr, "[CLEANUP] Warning: failed to remove chunk file %s: %v\n", filepath.Base(chunk), err)
		}
	}
}

// formatFileSize returns a human-readable file size
func formatFileSize(bytes int64) string {
	const (
		KB = 1024
		MB = KB * 1024
		GB = MB * 1024
	)

	switch {
	case bytes >= GB:
		return fmt.Sprintf("%.2f GB", float64(bytes)/float64(GB))
	case bytes >= MB:
		return fmt.Sprintf("%.2f MB", float64(bytes)/float64(MB))
	case bytes >= KB:
		return fmt.Sprintf("%.2f KB", float64(bytes)/float64(KB))
	default:
		return fmt.Sprintf("%d bytes", bytes)
	}
}
