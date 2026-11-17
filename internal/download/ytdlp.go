package download

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"downit/internal/extract"
)

// YtDlp lets yt-dlp fetch formats Downit can't (DASH fragments, odd
// protocols). destBase has no extension; the file it wrote is returned.
func YtDlp(ctx context.Context, x *extract.Context, pageURL, formatSpec, destBase, ffmpeg string, rate int64, conns int, p *Progress) (string, error) {
	tmpl := strings.ReplaceAll(destBase, "%", "%%") + ".%(ext)s"
	args := append([]string{}, extract.YtDlpArgs(x)...)
	args = append(args,
		"-f", formatSpec,
		"-o", tmpl,
		"--newline", "--progress", "--no-simulate", "--no-mtime", "--no-part",
		"--print", "after_move:filepath",
		"--progress-template", "download:DBP %(progress.downloaded_bytes)s %(progress.total_bytes)s %(progress.total_bytes_estimate)s",
		"--merge-output-format", "mkv",
		"-N", strconv.Itoa(max(conns, 1)),
	)
	if ffmpeg != "" {
		args = append(args, "--ffmpeg-location", ffmpeg)
	}
	if rate > 0 {
		args = append(args, "--limit-rate", strconv.FormatInt(rate, 10))
	}
	args = append(args, "--", pageURL)
	cmd := exec.CommandContext(ctx, extract.YtDlpPath(), args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	var (
		path      string
		base      int64 // bytes of earlier files (video, then audio)
		lastDone  int64
		lastTotal int64
	)
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if f, ok := strings.CutPrefix(line, "DBP "); ok {
			parts := strings.Fields(f)
			if len(parts) < 3 {
				continue
			}
			done := num(parts[0])
			total := num(parts[1])
			if total == 0 {
				total = num(parts[2])
			}
			if done < lastDone { // next file started
				base += max(lastTotal, lastDone)
			}
			lastDone, lastTotal = done, total
			p.Downloaded.Store(base + done)
			if total > 0 {
				p.Total.Store(base + total)
			}
			continue
		}
		if line != "" && !strings.HasPrefix(line, "[") {
			path = line
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if i := strings.LastIndex(msg, "ERROR:"); i >= 0 {
			msg = strings.TrimSpace(msg[i+6:])
		}
		return "", fmt.Errorf("yt-dlp: %s", msg)
	}
	if path == "" {
		return "", fmt.Errorf("yt-dlp did not say where it saved the file")
	}
	return path, nil
}

func num(s string) int64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return int64(f)
}
