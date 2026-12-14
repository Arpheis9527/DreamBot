package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// 下载相关的通用实现：Windows 和 macOS 共用，支持 8 路并发 + 实时进度。

// progressReader 包一层，边下边记进度。
type progressReader struct {
	r io.Reader
}

func (p progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		updateProgressAdd(int64(n))
	}
	return n, err
}

// progressAdder 只负责把写过的字节数记进进度。
type progressAdder struct{}

func (progressAdder) Write(p []byte) (int, error) {
	updateProgressAdd(int64(len(p)))
	return len(p), nil
}

// atWriter 把数据写到文件的指定偏移，配合 Range 并发下载用。
type atWriter struct {
	f   *os.File
	off int64
}

func (w *atWriter) Write(p []byte) (int, error) {
	n, err := w.f.WriteAt(p, w.off)
	w.off += int64(n)
	return n, err
}

// probeDownload 探一下文件大小和服务器是否支持 Range。
func probeDownload(c *http.Client, url string) (int64, bool) {
	req, err := http.NewRequest(http.MethodHead, url, nil)
	if err != nil {
		return 0, false
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	ranges := strings.Contains(strings.ToLower(resp.Header.Get("Accept-Ranges")), "bytes")
	return resp.ContentLength, ranges
}

// parallelDownload 把文件切成 workers 段并发下载，明显快于单连接。
func parallelDownload(c *http.Client, url, dst string, size int64, workers int) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		return err
	}
	if workers < 1 {
		workers = 1
	}
	chunk := (size + int64(workers) - 1) / int64(workers)
	errCh := make(chan error, workers)
	started := 0
	for i := 0; i < workers; i++ {
		start := int64(i) * chunk
		end := start + chunk - 1
		if end >= size {
			end = size - 1
		}
		if start > end {
			continue
		}
		started++
		go func(start, end int64) {
			var lastErr error
			for attempt := 0; attempt < 3; attempt++ {
				req, err := http.NewRequest(http.MethodGet, url, nil)
				if err != nil {
					lastErr = err
					continue
				}
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
				resp, err := c.Do(req)
				if err != nil {
					lastErr = err
					continue
				}
				if resp.StatusCode != http.StatusPartialContent {
					resp.Body.Close()
					lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
					continue
				}
				aw := &atWriter{f: f, off: start}
				if _, err := io.Copy(io.MultiWriter(aw, progressAdder{}), resp.Body); err != nil {
					resp.Body.Close()
					lastErr = err
					continue
				}
				resp.Body.Close()
				errCh <- nil
				return
			}
			errCh <- lastErr
		}(start, end)
	}
	for i := 0; i < started; i++ {
		if err := <-errCh; err != nil {
			return err
		}
	}
	return f.Sync()
}
