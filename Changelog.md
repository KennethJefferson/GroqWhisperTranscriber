# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [1.1.0] - 2025-01-05

### Added

- **Limit flag** (`-l`, `-limit`): Specify maximum number of files to transcribe
  - Useful for testing or processing in batches
  - Applied after filtering files that already have SRT files
  - Example: `groq-transcriber -l 10 C:\Audio`

### Changed

- Switched from positional arguments to flag-based CLI parsing
  - Workers now specified with `-w` or `-workers` flag
  - Directory remains as positional argument after flags
- Updated help output with examples and clearer flag documentation

## [1.0.0] - 2025-01-05

### Added

- Initial release
- Concurrent MP3-to-SRT transcription using Groq Whisper API
- Configurable worker pool (1-25 workers)
- Automatic skip of files with existing SRT transcriptions
- Large file handling via ffmpeg splitting (files >25MB)
- Rate limit handling with automatic retry and global worker pause
- Quota exhaustion detection with graceful exit
- Graceful shutdown on Ctrl+C with cleanup of temporary files
- Atomic SRT file writes (temp file + rename pattern)
- Progress bar with speed, elapsed time, and ETA
- Support for config.json in executable directory or CWD
