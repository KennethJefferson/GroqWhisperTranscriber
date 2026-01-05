package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// CleanupRegistry tracks files that need cleanup on shutdown
type CleanupRegistry struct {
	mu             sync.RWMutex
	chunkFiles     map[string]struct{} // Set of chunk file paths
	partialSRTs    map[string]struct{} // Set of temp SRT paths (.srt.tmp)
	cleanupStarted atomic.Bool         // Prevents duplicate cleanup
	cleanupDone    chan struct{}       // Signals cleanup completion
}

// NewCleanupRegistry creates a new cleanup registry
func NewCleanupRegistry() *CleanupRegistry {
	return &CleanupRegistry{
		chunkFiles:  make(map[string]struct{}),
		partialSRTs: make(map[string]struct{}),
		cleanupDone: make(chan struct{}),
	}
}

// RegisterChunk adds a chunk file to the cleanup registry
func (r *CleanupRegistry) RegisterChunk(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.chunkFiles[path] = struct{}{}
}

// UnregisterChunk removes a chunk file from the cleanup registry
func (r *CleanupRegistry) UnregisterChunk(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.chunkFiles, path)
}

// RegisterPartialSRT adds a temp SRT file to the cleanup registry
func (r *CleanupRegistry) RegisterPartialSRT(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.partialSRTs[path] = struct{}{}
}

// UnregisterPartialSRT removes a temp SRT file from the cleanup registry
func (r *CleanupRegistry) UnregisterPartialSRT(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.partialSRTs, path)
}

// PerformCleanup removes all tracked files with a timeout
func (r *CleanupRegistry) PerformCleanup() {
	// Ensure cleanup runs only once
	if !r.cleanupStarted.CompareAndSwap(false, true) {
		// Cleanup already in progress or done, wait for it
		<-r.cleanupDone
		return
	}
	defer close(r.cleanupDone)

	// Create cleanup context with timeout
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Get snapshots of files to clean up
	r.mu.RLock()
	chunks := make([]string, 0, len(r.chunkFiles))
	for chunk := range r.chunkFiles {
		chunks = append(chunks, chunk)
	}
	partials := make([]string, 0, len(r.partialSRTs))
	for partial := range r.partialSRTs {
		partials = append(partials, partial)
	}
	r.mu.RUnlock()

	// Nothing to clean up
	if len(chunks) == 0 && len(partials) == 0 {
		return
	}

	fmt.Printf("[CLEANUP] Removing %d chunk files and %d partial SRT files...\n", len(chunks), len(partials))

	var removed int

	// Clean up chunk files
	for _, chunk := range chunks {
		select {
		case <-ctx.Done():
			fmt.Fprintf(os.Stderr, "[CLEANUP] Timeout - %d files may remain\n", len(chunks)+len(partials)-removed)
			return
		default:
		}

		if err := os.Remove(chunk); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "[CLEANUP] Warning: failed to remove %s: %v\n", filepath.Base(chunk), err)
		} else if err == nil {
			removed++
		}
	}

	// Clean up partial SRT files
	for _, partial := range partials {
		select {
		case <-ctx.Done():
			fmt.Fprintf(os.Stderr, "[CLEANUP] Timeout - %d files may remain\n", len(chunks)+len(partials)-removed)
			return
		default:
		}

		if err := os.Remove(partial); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "[CLEANUP] Warning: failed to remove %s: %v\n", filepath.Base(partial), err)
		} else if err == nil {
			removed++
		}
	}

	fmt.Printf("[CLEANUP] Complete - removed %d files\n", removed)
}

// CleanupDone returns a channel that's closed when cleanup is complete
func (r *CleanupRegistry) CleanupDone() <-chan struct{} {
	return r.cleanupDone
}

// ShutdownCoordinator manages graceful shutdown
type ShutdownCoordinator struct {
	ctx          context.Context
	cancel       context.CancelFunc
	registry     *CleanupRegistry
	shutdownOnce sync.Once
	reason       string
}

// NewShutdownCoordinator creates a new shutdown coordinator
func NewShutdownCoordinator(registry *CleanupRegistry) *ShutdownCoordinator {
	ctx, cancel := context.WithCancel(context.Background())
	return &ShutdownCoordinator{
		ctx:      ctx,
		cancel:   cancel,
		registry: registry,
	}
}

// InitiateShutdown triggers graceful shutdown
func (s *ShutdownCoordinator) InitiateShutdown(reason string) {
	s.shutdownOnce.Do(func() {
		s.reason = reason
		fmt.Printf("[SHUTDOWN] Initiating shutdown: %s\n", reason)
		s.cancel()
	})
}

// IsShuttingDown returns true if shutdown has been initiated
func (s *ShutdownCoordinator) IsShuttingDown() bool {
	select {
	case <-s.ctx.Done():
		return true
	default:
		return false
	}
}

// Context returns the cancellable context
func (s *ShutdownCoordinator) Context() context.Context {
	return s.ctx
}

// Reason returns the shutdown reason (empty if not shutting down)
func (s *ShutdownCoordinator) Reason() string {
	return s.reason
}
