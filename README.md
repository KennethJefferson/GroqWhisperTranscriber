# Groq Whisper Transcriber

A concurrent Go CLI application that automatically transcribes MP3 files to SRT format using Groq's Whisper API. Features configurable concurrency, automatic large file splitting, rate limit handling, and graceful shutdown.

## Features

- **Concurrent Processing**: Configurable worker pool (1-25 workers) for parallel transcription
- **Batch Limiting**: Process a specific number of files with `-limit` flag
- **Large File Support**: Automatic splitting of files >25MB using ffmpeg (2-minute chunks)
- **Rate Limit Handling**: Global coordination when API limits hit, automatic retry with backoff
- **Quota Management**: Graceful exit when hourly API quota exhausted
- **Graceful Shutdown**: Clean termination on Ctrl+C with automatic cleanup of temporary files
- **Progress Tracking**: Real-time progress bar with speed and ETA estimates
- **Skip Existing**: Automatically skips files that already have corresponding SRT files

## Requirements

- Go 1.21 or later
- Groq API key ([get one here](https://console.groq.com/))
- ffmpeg (optional, required for large file splitting)

## Installation

```bash
git clone https://github.com/yourusername/GroqWhisperTranscriber.git
cd GroqWhisperTranscriber
go build -o groq-transcriber.exe
```

## Configuration

Create a `config.json` file in the same directory as the executable:

```json
{
  "api_key": "your_groq_api_key_here"
}
```

## Usage

```bash
groq-transcriber [flags] <directory>
```

### Flags

| Flag | Shorthand | Default | Description |
|------|-----------|---------|-------------|
| `-workers` | `-w` | 1 | Number of parallel workers (max: 25) |
| `-limit` | `-l` | 0 | Maximum files to transcribe (0 = no limit) |

### Examples

```bash
# Basic usage (1 worker)
groq-transcriber.exe C:\Audio

# With 5 concurrent workers
groq-transcriber.exe -w 5 C:\Audio

# Limit to first 100 files
groq-transcriber.exe -l 100 C:\Audio

# Combined: 50 files max with 5 workers
groq-transcriber.exe -l 50 -w 5 C:\Audio
```

See [Usage.md](Usage.md) for detailed documentation.

### Example Output

```
Groq Whisper Transcriber
========================

Scanning directory: C:\Audio
Found 50 MP3 file(s)

45 file(s) need transcription
Starting 5 worker(s)

[Worker 1] Processing (1/45): lecture01.mp3
[Worker 2] Processing (2/45): lecture02.mp3
  [SPLIT] File too large (35.50 MB), splitting with ffmpeg...
  [SPLIT] Created 13 chunks, transcribing...
[Worker 1] SUCCESS: lecture01.mp3 -> lecture01.srt
Transcribing  50% |█████████████████████████░░░░░░░░░░░░░░░░░░░░░░░░░| (23/45, 2 files/min) [5m:5m]

========================
Processing Complete
========================
Total files found:     50
Skipped (SRT exists):  5
Processed:             45
  - Successful:        44
  - Failed:            1
  - Split (large):     12
Total time:            10m30s
Average per file:      14s
========================
```

## How It Works

1. **Discovery**: Recursively scans directory for MP3 files
2. **Filtering**: Skips files that already have corresponding SRT files
3. **Size Check**: Files >25MB are split into 2-minute chunks using ffmpeg
4. **Transcription**: Uploads to Groq's Whisper API (`whisper-large-v3-turbo` model)
5. **Combination**: For split files, transcriptions are joined into single SRT
6. **Cleanup**: Temporary chunk files are automatically removed

## Large File Handling

Files exceeding 25MB are automatically handled:

1. Split into 2-minute chunks using ffmpeg (no re-encoding)
2. Each chunk transcribed separately
3. Results combined into single SRT file
4. Chunk files cleaned up automatically

Supports filenames with special characters like `[brackets]`.

## Rate Limiting

The application handles Groq's rate limits automatically:

- **429 Responses**: All workers pause, then retry with parsed delay
- **Quota Exhaustion**: Graceful shutdown when hourly limit reached (400,000 audio seconds)
- **Retry Logic**: Up to 3 attempts per file with exponential backoff

## Graceful Shutdown

Press Ctrl+C to initiate graceful shutdown:

- First Ctrl+C: Completes current files, cleans up temp files, exits
- Second Ctrl+C: Force quit (may leave temp files)

Automatically cleans up:
- Temporary audio chunk files (`.chunk_XXX.mp3`)
- Incomplete SRT files (`.srt.tmp`)

## API Details

- **Endpoint**: `https://api.groq.com/openai/v1/audio/transcriptions`
- **Model**: `whisper-large-v3-turbo`
- **Auth**: Bearer token
- **Timeout**: 10 minutes per file

## Output Format

Generates `.srt` files with plain transcription text (no timestamps). The output uses the SRT extension for compatibility but contains continuous text rather than timestamped segments.

For true SRT format with timestamps, the API's `verbose_json` response format would need to be implemented.

## File Structure

```
GroqWhisperTranscriber/
├── main.go          # Main application, workers, API calls
├── splitter.go      # FFmpeg splitting, chunk management
├── cleanup.go       # Graceful shutdown, cleanup registry
├── config.json      # API key configuration
├── go.mod           # Go module definition
├── go.sum           # Dependency checksums
├── README.md        # This file
├── Usage.md         # Detailed usage documentation
├── Changelog.md     # Version history
└── CLAUDE.md        # Development documentation
```

## Troubleshooting

### "config.json not found"
Create a `config.json` file in the same directory as the executable with your Groq API key.

### "ffmpeg not found"
Install ffmpeg and ensure it's in your PATH. Large files (>25MB) require ffmpeg for splitting.

### "Rate limit exceeded"
The application handles this automatically with retries. If quota exhausted, wait until the next hour.

### Files with brackets `[]` not processing
Fixed in latest version. Uses `os.ReadDir` instead of `filepath.Glob` to handle special characters.

## License

MIT License
