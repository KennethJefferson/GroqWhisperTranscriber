# Groq Whisper Transcriber - Usage Guide

A concurrent CLI application that transcribes MP3 files to SRT format using Groq's Whisper API.

## Installation

### Build from Source

```bash
go build -o groq-transcriber.exe
```

### Configuration

Create a `config.json` file in the same directory as the executable:

```json
{
  "api_key": "your_groq_api_key_here"
}
```

Get your API key from [Groq Console](https://console.groq.com/).

## Usage

```
groq-transcriber [flags] <directory>
```

### Arguments

| Argument | Description |
|----------|-------------|
| `directory` | Directory to recursively search for MP3 files (required) |

### Flags

| Flag | Shorthand | Default | Description |
|------|-----------|---------|-------------|
| `-workers` | `-w` | 1 | Number of parallel workers (max: 25) |
| `-limit` | `-l` | 0 | Maximum files to transcribe (0 = no limit) |

## Examples

### Basic Usage

Transcribe all MP3 files in a directory:

```bash
groq-transcriber.exe C:\Audio
```

### Multiple Workers

Use 5 concurrent workers for faster processing:

```bash
groq-transcriber.exe -w 5 C:\Audio
```

### Limit Files

Process only the first 10 files that need transcription:

```bash
groq-transcriber.exe -l 10 C:\Audio
```

### Combined Flags

Process max 50 files with 5 workers:

```bash
groq-transcriber.exe -l 50 -w 5 C:\Audio
```

### Current Directory

Process files in the current directory:

```bash
groq-transcriber.exe .
```

## Behavior

### File Discovery

- Recursively scans the specified directory for `.mp3` files
- Automatically skips files that already have corresponding `.srt` files
- The `-limit` flag is applied after filtering (limits files that need transcription)

### Output

- Creates `.srt` files alongside the original `.mp3` files
- Example: `episode.mp3` → `episode.srt`
- Output contains plain transcription text (no timestamps)

### Large File Handling

Files exceeding 25MB are automatically split using ffmpeg:

- Requires ffmpeg installed and in PATH
- Files are split into 2-minute chunks
- Chunks are transcribed separately and combined
- Temporary chunk files are cleaned up automatically

### Rate Limiting

- Automatically handles Groq API rate limits (HTTP 429)
- All workers pause when rate limit is hit
- Retries up to 3 times per file
- Gracefully exits when hourly quota is exhausted

### Graceful Shutdown

- Press `Ctrl+C` once for graceful shutdown (completes current files, cleans up)
- Press `Ctrl+C` twice for immediate exit
- Temporary files are automatically cleaned up on shutdown

## Progress Display

The application shows real-time progress:

```
Transcribing │████████████████████░░░░░░░░░░│ 5/10 (50%) [1.2 files/s] [00:05 < 00:05]
```

- Progress bar with file count
- Processing speed (files per second)
- Elapsed time and ETA

## Exit Codes

| Code | Description |
|------|-------------|
| 0 | Success (or no files to process) |
| 1 | Error (invalid arguments, missing config, etc.) |

## Requirements

- Go 1.21+ (for building)
- Groq API key
- ffmpeg (optional, for large file handling)

## Troubleshooting

### "config file not found"

Ensure `config.json` exists in either:
1. The same directory as the executable
2. The current working directory

### "Large files will fail without ffmpeg"

Install ffmpeg and ensure it's in your PATH for files larger than 25MB.

### Rate limit errors

The Groq free tier has hourly limits. If you hit the quota:
- Wait until the next hour
- Consider reducing worker count to spread requests over time
