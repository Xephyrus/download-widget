package downloader

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Xephyrus/download-widget/internal/db"
	"github.com/Xephyrus/download-widget/internal/safepath"
)

var ugoiraFrameName = regexp.MustCompile(`(?i)^\d+\.(jpe?g|png|gif|webp)$`)

type ugoiraFrame struct {
	File  string `json:"file"`
	Delay int    `json:"delay"`
}

func (s *Service) downloadUgoira(ctx context.Context, taskID, artworkID string, illust map[string]any, cookie string, proxyPort int, notify Notifier) {
	if err := safepath.ValidateFolderID(artworkID); err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}

	metaResp, err := s.FetchUgoiraMeta(artworkID, cookie, proxyPort)
	if err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}
	metaBody, err := illustBody(metaResp)
	if err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: "ugoira_meta 响应缺少 body"})
		return
	}
	originalSrc, _ := metaBody["originalSrc"].(string)
	originalSrc = strings.TrimSpace(originalSrc)
	if originalSrc == "" {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: "ugoira_meta 缺少 originalSrc"})
		return
	}

	client, port, err := s.httpClient(proxyPort)
	if err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}

	title := titleOf(illust, artworkID)
	folderName := db.UgoiraDirName(artworkID)
	taskDir := filepath.Join(s.cfg.DownloadDir, folderName)
	zipPath := taskDir + ".zip"

	notify(ProgressEvent{
		Type:       "info",
		TaskID:     taskID,
		FolderID:   artworkID,
		IllustType: db.IllustTypeUgoira,
		Error:      fmt.Sprintf("作品类型 UGOIRA · %s · 使用代理 %s:%d", title, s.cfg.ProxyHost, port),
	})

	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}

	zipName := folderName + ".zip"
	notify(ProgressEvent{
		Type:       "start",
		TaskID:     taskID,
		FolderID:   artworkID,
		IllustType: db.IllustTypeUgoira,
		Current:    1,
		Total:      1,
		Filename:   zipName,
		URL:        originalSrc,
	})

	if err := s.downloadZip(ctx, client, originalSrc, zipPath, cookie); err != nil {
		_ = os.Remove(zipPath)
		if ctx.Err() != nil {
			notify(ProgressEvent{
				Type:       "cancelled",
				TaskID:     taskID,
				FolderID:   artworkID,
				IllustType: db.IllustTypeUgoira,
				Error:      "下载已中断",
				DownloadDir: taskDir,
			})
			return
		}
		notify(ProgressEvent{
			Type:       "error",
			TaskID:     taskID,
			FolderID:   artworkID,
			IllustType: db.IllustTypeUgoira,
			Current:    1,
			Total:      1,
			Filename:   zipName,
			Error:      err.Error(),
		})
		notify(ProgressEvent{
			Type:         "complete",
			TaskID:       taskID,
			FolderID:     artworkID,
			IllustType:   db.IllustTypeUgoira,
			SuccessCount: 0,
			FailCount:    1,
			Total:        1,
			DownloadDir:  taskDir,
		})
		return
	}

	notify(ProgressEvent{
		Type:       "success",
		TaskID:     taskID,
		FolderID:   artworkID,
		IllustType: db.IllustTypeUgoira,
		Current:    1,
		Total:      1,
		Filename:   zipName,
	})
	notify(ProgressEvent{Type: "info", TaskID: taskID, FolderID: artworkID, IllustType: 2, Error: "正在解压 ugoira…"})

	if err := extractZipSafe(zipPath, taskDir); err != nil {
		_ = os.Remove(zipPath)
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: "解压失败: " + err.Error()})
		return
	}
	_ = os.Remove(zipPath)
	notify(ProgressEvent{Type: "info", TaskID: taskID, FolderID: artworkID, IllustType: 2, Error: "解压完成，已删除压缩包"})

	for _, legacy := range []string{"data.js", "index.html"} {
		_ = os.Remove(filepath.Join(taskDir, legacy))
	}

	frames := parseUgoiraFrames(metaBody)
	metaPayload := map[string]any{
		"src":         metaBody["src"],
		"originalSrc": originalSrc,
		"mime_type":   metaBody["mime_type"],
		"frames":      frames,
	}
	if metaPayload["mime_type"] == nil || metaPayload["mime_type"] == "" {
		metaPayload["mime_type"] = "image/jpeg"
	}
	rawMeta, _ := json.Marshal(metaPayload)

	// Folder id stays numeric; on-disk dir is {id}_ugoira1920x1080. Title is metadata only.
	_ = s.store.UpsertFolderTyped(artworkID, artworkID, taskDir, db.IllustTypeUgoira, title, rawMeta)
	if tags := extractTags(illust); len(tags) > 0 {
		_ = s.store.SetFolderTags(artworkID, tags)
	}

	entries, _ := os.ReadDir(taskDir)
	fileCount := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !ugoiraFrameName.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		_ = s.store.AddFile(artworkID, e.Name(), info.Size(), filepath.Join(taskDir, e.Name()))
		fileCount++
	}

	notify(ProgressEvent{
		Type:         "info",
		TaskID:       taskID,
		FolderID:     artworkID,
		IllustType:   db.IllustTypeUgoira,
		Error:        fmt.Sprintf("已索引 %d 帧（meta %d 帧）", fileCount, len(frames)),
	})
	notify(ProgressEvent{
		Type:         "complete",
		TaskID:       taskID,
		FolderID:     artworkID,
		IllustType:   db.IllustTypeUgoira,
		SuccessCount: 1,
		FailCount:    0,
		Total:        1,
		DownloadDir:  taskDir,
	})
}

func parseUgoiraFrames(metaBody map[string]any) []ugoiraFrame {
	raw, _ := metaBody["frames"].([]any)
	out := make([]ugoiraFrame, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		file, _ := m["file"].(string)
		file = strings.TrimSpace(file)
		if file == "" {
			continue
		}
		delay := 45
		switch v := m["delay"].(type) {
		case float64:
			delay = int(v)
		case json.Number:
			n, _ := v.Int64()
			delay = int(n)
		case int:
			delay = v
		}
		if delay < 1 {
			delay = 1
		}
		out = append(out, ugoiraFrame{File: file, Delay: delay})
	}
	return out
}

func (s *Service) downloadZip(ctx context.Context, client *http.Client, rawURL, savePath, cookie string) error {
	var lastErr error
	for attempt := 1; attempt <= maxDownloadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := s.downloadAttempt(ctx, client, rawURL, savePath, cookie)
		if err == nil {
			return nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !isRetryableDownloadErr(err) || attempt == maxDownloadAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * time.Second):
		}
	}
	return lastErr
}

func extractZipSafe(zipPath, destDir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()

	destDir = filepath.Clean(destDir)
	for _, f := range r.File {
		name := filepath.Clean(f.Name)
		if name == "." || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			continue
		}
		// flatten to basename — ugoira zips are flat frame lists
		base := filepath.Base(name)
		if base == "." || base == ".." || base == "" {
			continue
		}
		target := filepath.Join(destDir, base)
		if !strings.HasPrefix(target, destDir+string(filepath.Separator)) && target != destDir {
			continue
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, 0o755)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := writeZipFile(f, target); err != nil {
			return err
		}
	}
	return nil
}

func writeZipFile(f *zip.File, target string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	out, err := os.Create(target)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, rc)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(target)
		return copyErr
	}
	return closeErr
}
