//go:build !windows && !darwin

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// maybeCheckPCUpdate 该平台没有自动安装，启动时不处理。
func maybeCheckPCUpdate() {}

// checkPCUpdate 查 GitHub latest.json，告诉界面有没有新版本和下载地址。
func checkPCUpdate(ctx context.Context) (*UpdateInfo, error) {
	c := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://raterbot.site/dreambot/latest.json", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var m struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return nil, err
	}
	info := &UpdateInfo{
		Current:     appVersion,
		Latest:      m.Version,
		Available:   versionNewer(m.Version, appVersion),
		DownloadURL: "https://raterbot.site/dreambot/",
		CanApply:    false,
		Notes:       "Linux 服务器请下载新包后运行 update-server.sh 更新",
	}
	return info, nil
}

func applyPCUpdate(ctx context.Context) error {
	return fmt.Errorf("Linux 服务器不支持在线安装，请用 update-server.sh 或手动替换二进制")
}