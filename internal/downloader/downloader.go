package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Xephyrus/download-widget/internal/config"
	"github.com/Xephyrus/download-widget/internal/db"
	"github.com/Xephyrus/download-widget/internal/safepath"
)

type ProgressEvent struct {
	Type         string `json:"type"`
	TaskID       string `json:"taskId"`
	FolderID     string `json:"folderId,omitempty"`
	IllustType   int    `json:"illustType,omitempty"`
	Current      int    `json:"current,omitempty"`
	Total        int    `json:"total,omitempty"`
	Filename     string `json:"filename,omitempty"`
	URL          string `json:"url,omitempty"`
	Filepath     string `json:"filepath,omitempty"`
	Error        string `json:"error,omitempty"`
	SuccessCount int    `json:"successCount,omitempty"`
	FailCount    int    `json:"failCount,omitempty"`
	DownloadDir  string `json:"downloadDir,omitempty"`
}

type Notifier func(ProgressEvent)

type Service struct {
	cfg   config.Config
	store *db.Store
}

// AllowedProxyPorts are the only ports the UI / clients may select.
var AllowedProxyPorts = []int{7897, 7890}

const (
	maxDownloadAttempts = 3
	maxWorkers          = 16
)

func New(cfg config.Config, store *db.Store) *Service {
	return &Service{cfg: cfg, store: store}
}

func (s *Service) BatchDownload(ctx context.Context, taskID string, urls []string, cookie, taskName string, proxyPort, workers int, notify Notifier) {
	folderID := strings.TrimSpace(taskName)
	if folderID == "" {
		folderID = taskID
	}
	if err := safepath.ValidateFolderID(folderID); err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}

	client, port, err := s.httpClient(proxyPort)
	if err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}

	workers = s.resolveWorkers(workers)
	notify(ProgressEvent{
		Type:   "info",
		TaskID: taskID,
		Error:  fmt.Sprintf("使用代理 %s:%d，并发 %d 线程", s.cfg.ProxyHost, port, workers),
	})

	taskDir := filepath.Join(s.cfg.DownloadDir, folderID)
	_ = os.MkdirAll(taskDir, 0o755)
	_ = s.store.UpsertFolderTyped(folderID, folderID, taskDir, 0, "", nil)

	var successCount, failCount atomic.Int64
	total := len(urls)

	notifyCancelled := func() {
		notify(ProgressEvent{
			Type:         "cancelled",
			TaskID:       taskID,
			FolderID:     folderID,
			IllustType:   0,
			SuccessCount: int(successCount.Load()),
			FailCount:    int(failCount.Load()),
			Total:        total,
			Error:        "下载已中断",
			DownloadDir:  taskDir,
		})
	}

	type job struct {
		index  int
		rawURL string
	}

	jobs := make(chan job)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					return
				}
				s.downloadOne(ctx, client, taskID, folderID, taskDir, j.index, total, j.rawURL, cookie, notify, &successCount, &failCount)
				if ctx.Err() != nil {
					return
				}
				if s.cfg.DelayMS > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Duration(s.cfg.DelayMS) * time.Millisecond):
					}
				}
			}
		}()
	}

dispatch:
	for i, rawURL := range urls {
		select {
		case <-ctx.Done():
			break dispatch
		case jobs <- job{index: i, rawURL: rawURL}:
		}
	}
	close(jobs)
	wg.Wait()

	if ctx.Err() != nil {
		notifyCancelled()
		return
	}

	notify(ProgressEvent{
		Type:         "complete",
		TaskID:       taskID,
		FolderID:     folderID,
		IllustType:   0,
		SuccessCount: int(successCount.Load()),
		FailCount:    int(failCount.Load()),
		Total:        total,
		DownloadDir:  taskDir,
	})
}

// DownloadByID fetches Pixiv metadata, classifies by illustType, then downloads.
// Type 0/1 → still images under DOWNLOAD_DIR/{id}/
// Type 2 → ugoira zip extract under DOWNLOAD_DIR/{id}_ugoira1920x1080/
// fallbackURL/fallbackCount are used when the ajax body omits urls.original.
func (s *Service) DownloadByID(ctx context.Context, taskID, artworkID, cookie string, proxyPort, workers int, fallbackURL string, fallbackCount int, notify Notifier) {
	artworkID = normalizeArtworkID(artworkID)
	if artworkID == "" {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: "无效的作品 ID"})
		return
	}
	if strings.TrimSpace(cookie) == "" {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: "请输入 Pixiv Cookie"})
		return
	}
	if !cookieHasPHPSESSID(cookie) {
		notify(ProgressEvent{
			Type:   "info",
			TaskID: taskID,
			Error:  "Cookie 似乎缺少 PHPSESSID（HttpOnly，不能用 document.cookie 复制）。若原图 URL 为空或 403，请从开发者工具 Network 请求头复制完整 Cookie。",
		})
	}

	data, err := s.FetchArtwork(artworkID, cookie, proxyPort)
	if err != nil {
		// API failed but user already provided a still URL — download as illust.
		if strings.TrimSpace(fallbackURL) != "" {
			notify(ProgressEvent{
				Type:   "info",
				TaskID: taskID,
				Error:  "作品信息获取失败（" + err.Error() + "），改用表单中的原图 URL 下载",
			})
			urls, genErr := expandPagedURLs(fallbackURL, fallbackCount)
			if genErr != nil {
				notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: genErr.Error()})
				return
			}
			s.batchDownloadTyped(ctx, taskID, artworkID, artworkID, 0, urls, cookie, proxyPort, workers, notify)
			return
		}
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}
	body, err := illustBody(data)
	if err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}

	switch illustTypeOf(body) {
	case 0, 1:
		urls, err := s.buildOriginalURLs(artworkID, body, cookie, proxyPort, fallbackURL, fallbackCount)
		if err != nil {
			notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
			return
		}
		title := titleOf(body, artworkID)
		illustType := illustTypeOf(body)
		notify(ProgressEvent{
			Type:       "info",
			TaskID:     taskID,
			FolderID:   artworkID,
			IllustType: illustType,
			Error:      fmt.Sprintf("作品类型 %s · %s · %d 页", typeLabel(illustType), title, len(urls)),
		})
		s.batchDownloadTyped(ctx, taskID, artworkID, title, illustType, urls, cookie, proxyPort, workers, notify)
		if tags := extractTags(body); len(tags) > 0 {
			_ = s.store.SetFolderTags(artworkID, tags)
		}
	case 2:
		s.downloadUgoira(ctx, taskID, artworkID, body, cookie, proxyPort, notify)
	default:
		notify(ProgressEvent{
			Type:   "task_error",
			TaskID: taskID,
			Error:  fmt.Sprintf("未知的 illustType: %d", illustTypeOf(body)),
		})
	}
}

func typeLabel(t int) string {
	switch t {
	case 2:
		return "UGOIRA"
	case 1:
		return "MANGA"
	default:
		return "ILLUST"
	}
}

func (s *Service) buildOriginalURLs(artworkID string, body map[string]any, cookie string, proxyPort int, fallbackURL string, fallbackCount int) ([]string, error) {
	count := pageCountOf(body)
	original := originalURLOf(body)

	if original == "" {
		if pages, err := s.fetchIllustPageURLs(artworkID, cookie, proxyPort); err == nil && len(pages) > 0 {
			return pages, nil
		}
	}

	if original == "" {
		original = strings.TrimSpace(fallbackURL)
		if original != "" && fallbackCount > 0 {
			count = fallbackCount
		}
	}
	if original == "" {
		return nil, fmt.Errorf("作品缺少原图 URL（请填写第一张原图 URL，或检查 Cookie 是否含 PHPSESSID）")
	}
	if count < 1 {
		count = 1
	}
	return expandPagedURLs(original, count)
}

func (s *Service) fetchIllustPageURLs(artworkID, cookie string, proxyPort int) ([]string, error) {
	data, err := s.fetchPixivJSON("https://www.pixiv.net/ajax/illust/"+url.PathEscape(artworkID)+"/pages?lang=zh", cookie, proxyPort)
	if err != nil {
		return nil, err
	}
	raw, ok := data["body"].([]any)
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("pages 响应为空")
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		urls, _ := m["urls"].(map[string]any)
		if urls == nil {
			continue
		}
		sURL, _ := urls["original"].(string)
		sURL = strings.TrimSpace(sURL)
		if sURL == "" {
			if reg, _ := urls["regular"].(string); strings.TrimSpace(reg) != "" {
				sURL = masterToOriginalURL(strings.TrimSpace(reg))
			}
		}
		if sURL != "" {
			out = append(out, sURL)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("pages 中无原图 URL")
	}
	return out, nil
}

func expandPagedURLs(sample string, count int) ([]string, error) {
	sample = strings.TrimSpace(sample)
	if sample == "" {
		return nil, fmt.Errorf("请输入示例图片 URL")
	}
	if i := strings.IndexAny(sample, "\r\n"); i >= 0 {
		sample = strings.TrimSpace(sample[:i])
	}
	const marker = "_p"
	idx := strings.LastIndex(strings.ToLower(sample), marker)
	if idx < 0 {
		return nil, fmt.Errorf("URL 格式不正确，应为 ..._p0.jpg 格式")
	}
	rest := sample[idx+2:]
	dot := strings.Index(rest, ".")
	if dot < 0 {
		return nil, fmt.Errorf("URL 格式不正确，应为 ..._p0.jpg 格式")
	}
	base := sample[:idx+2]
	ext := rest[dot+1:]
	if q := strings.IndexAny(ext, "?#"); q >= 0 {
		ext = ext[:q]
	}
	if count < 1 {
		count = 1
	}
	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, fmt.Sprintf("%s%d.%s", base, i, ext))
	}
	return out, nil
}

func (s *Service) batchDownloadTyped(ctx context.Context, taskID, folderID, title string, illustType int, urls []string, cookie string, proxyPort, workers int, notify Notifier) {
	if err := safepath.ValidateFolderID(folderID); err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}

	client, port, err := s.httpClient(proxyPort)
	if err != nil {
		notify(ProgressEvent{Type: "task_error", TaskID: taskID, Error: err.Error()})
		return
	}

	workers = s.resolveWorkers(workers)
	notify(ProgressEvent{
		Type:       "info",
		TaskID:     taskID,
		FolderID:   folderID,
		IllustType: illustType,
		Error:      fmt.Sprintf("使用代理 %s:%d，并发 %d 线程", s.cfg.ProxyHost, port, workers),
	})

	taskDir := filepath.Join(s.cfg.DownloadDir, folderID)
	_ = os.MkdirAll(taskDir, 0o755)
	// Folder name / on-disk dir always use artwork id; title is metadata only.
	_ = s.store.UpsertFolderTyped(folderID, folderID, taskDir, illustType, title, nil)

	var successCount, failCount atomic.Int64
	total := len(urls)

	notifyCancelled := func() {
		notify(ProgressEvent{
			Type:         "cancelled",
			TaskID:       taskID,
			FolderID:     folderID,
			IllustType:   illustType,
			SuccessCount: int(successCount.Load()),
			FailCount:    int(failCount.Load()),
			Total:        total,
			Error:        "下载已中断",
			DownloadDir:  taskDir,
		})
	}

	type job struct {
		index  int
		rawURL string
	}

	jobs := make(chan job)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					return
				}
				s.downloadOne(ctx, client, taskID, folderID, taskDir, j.index, total, j.rawURL, cookie, notify, &successCount, &failCount)
				if ctx.Err() != nil {
					return
				}
				if s.cfg.DelayMS > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Duration(s.cfg.DelayMS) * time.Millisecond):
					}
				}
			}
		}()
	}

dispatch:
	for i, rawURL := range urls {
		select {
		case <-ctx.Done():
			break dispatch
		case jobs <- job{index: i, rawURL: rawURL}:
		}
	}
	close(jobs)
	wg.Wait()

	if ctx.Err() != nil {
		notifyCancelled()
		return
	}

	notify(ProgressEvent{
		Type:         "complete",
		TaskID:       taskID,
		FolderID:     folderID,
		IllustType:   illustType,
		SuccessCount: int(successCount.Load()),
		FailCount:    int(failCount.Load()),
		Total:        total,
		DownloadDir:  taskDir,
	})
}

func (s *Service) resolveWorkers(want int) int {
	n := want
	if n <= 0 {
		n = s.cfg.Workers
	}
	if n < 1 {
		n = 5
	}
	if n > maxWorkers {
		n = maxWorkers
	}
	return n
}

func (s *Service) downloadOne(
	ctx context.Context,
	client *http.Client,
	taskID, folderID, taskDir string,
	index, total int,
	rawURL, cookie string,
	notify Notifier,
	successCount, failCount *atomic.Int64,
) {
	filename := safepath.FilenameFromURL(rawURL)
	savePath := filepath.Join(taskDir, filename)
	base := strings.TrimSuffix(filename, filepath.Ext(filename))
	current := index + 1

	if existing, ok, err := s.store.FileExists(folderID, filename); err == nil && ok {
		notify(ProgressEvent{
			Type:     "skipped",
			TaskID:   taskID,
			Current:  current,
			Total:    total,
			Filename: existing,
			URL:      rawURL,
			Filepath: filepath.Join(taskDir, existing),
		})
		return
	} else if pathExistsAnyExt(taskDir, base) {
		existingName := findExistingName(taskDir, base)
		info, _ := os.Stat(filepath.Join(taskDir, existingName))
		var size int64
		if info != nil {
			size = info.Size()
		}
		_ = s.store.AddFile(folderID, existingName, size, filepath.Join(taskDir, existingName))
		notify(ProgressEvent{
			Type:     "skipped",
			TaskID:   taskID,
			Current:  current,
			Total:    total,
			Filename: existingName,
			URL:      rawURL,
			Filepath: filepath.Join(taskDir, existingName),
		})
		return
	}

	notify(ProgressEvent{
		Type:     "start",
		TaskID:   taskID,
		Current:  current,
		Total:    total,
		Filename: filename,
		URL:      rawURL,
	})

	finalPath, err := s.downloadImage(ctx, client, rawURL, savePath, cookie)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		failCount.Add(1)
		notify(ProgressEvent{
			Type:     "error",
			TaskID:   taskID,
			Current:  current,
			Total:    total,
			Filename: filename,
			URL:      rawURL,
			Error:    err.Error(),
		})
		return
	}

	successCount.Add(1)
	info, _ := os.Stat(finalPath)
	var size int64
	if info != nil {
		size = info.Size()
	}
	finalName := filepath.Base(finalPath)
	_ = s.store.AddFile(folderID, finalName, size, finalPath)
	notify(ProgressEvent{
		Type:     "success",
		TaskID:   taskID,
		Current:  current,
		Total:    total,
		Filename: finalName,
		URL:      rawURL,
		Filepath: finalPath,
	})
}

func (s *Service) httpClient(proxyPort int) (*http.Client, int, error) {
	port, err := s.resolveProxyPort(proxyPort)
	if err != nil {
		return nil, 0, err
	}
	proxyURL := &url.URL{
		Scheme: "http",
		Host:   net.JoinHostPort(s.cfg.ProxyHost, fmt.Sprintf("%d", port)),
	}

	headerTimeout := time.Duration(s.cfg.TimeoutSec) * time.Second
	if headerTimeout <= 0 {
		headerTimeout = 60 * time.Second
	}

	// Do not set Client.Timeout: it covers the entire request including body
	// reads and truncates large Pixiv originals ("context deadline exceeded
	// while reading body"). Cancellation uses the per-request context.
	transport := &http.Transport{
		Proxy: http.ProxyURL(proxyURL),
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: maxWorkers,
		MaxConnsPerHost:     maxWorkers,
		IdleConnTimeout:     90 * time.Second,
	}
	client := &http.Client{Transport: transport}
	return client, port, nil
}

func (s *Service) resolveProxyPort(want int) (int, error) {
	if want != 0 {
		if !isAllowedProxyPort(want) {
			return 0, fmt.Errorf("不支持的代理端口 %d（可选 7897 / 7890）", want)
		}
		if !proxyReachable(s.cfg.ProxyHost, want) {
			return 0, fmt.Errorf("代理 %s:%d 不可用", s.cfg.ProxyHost, want)
		}
		return want, nil
	}

	tried := make([]int, 0, 3)
	seen := map[int]struct{}{}
	for _, p := range append([]int{s.cfg.ProxyPort}, AllowedProxyPorts...) {
		if p <= 0 || !isAllowedProxyPort(p) {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		tried = append(tried, p)
		if proxyReachable(s.cfg.ProxyHost, p) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("未检测到可用代理（已试 %v）", tried)
}

func isAllowedProxyPort(port int) bool {
	for _, p := range AllowedProxyPorts {
		if p == port {
			return true
		}
	}
	return false
}

func proxyReachable(host string, port int) bool {
	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	conn, err := net.DialTimeout("tcp", addr, 400*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (s *Service) downloadImage(ctx context.Context, client *http.Client, rawURL, savePath, cookie string) (string, error) {
	currentExt := strings.ToLower(strings.TrimPrefix(filepath.Ext(savePath), "."))
	tryExts := uniqueExts(currentExt, []string{"jpg", "png"})

	var lastErr error
	for _, ext := range tryExts {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		targetURL := rawURL
		targetPath := savePath
		if ext != currentExt {
			targetURL = replaceExtInURL(rawURL, ext)
			targetPath = replaceExtInPath(savePath, ext)
		}

		if err := s.downloadOnce(ctx, client, targetURL, targetPath, cookie); err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			lastErr = err
			continue
		}
		return targetPath, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("所有格式下载失败: %s", rawURL)
	}
	return "", lastErr
}

func (s *Service) downloadOnce(ctx context.Context, client *http.Client, rawURL, savePath, cookie string) error {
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
		backoff := time.Duration(attempt) * time.Second
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
	}
	return lastErr
}

func (s *Service) downloadAttempt(ctx context.Context, client *http.Client, rawURL, savePath, cookie string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://www.pixiv.net/")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(savePath), 0o755); err != nil {
		return err
	}
	tmp := savePath + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	return os.Rename(tmp, savePath)
}

func isRetryableDownloadErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "Client.Timeout"),
		strings.Contains(msg, "context deadline exceeded"),
		strings.Contains(msg, "connection reset"),
		strings.Contains(msg, "connection refused"),
		strings.Contains(msg, "TLS handshake timeout"),
		strings.Contains(msg, "i/o timeout"),
		strings.Contains(msg, "EOF"),
		strings.Contains(msg, "HTTP 429"),
		strings.Contains(msg, "HTTP 503"):
		return true
	default:
		return false
	}
}

var extInURL = regexp.MustCompile(`\.(jpg|png)(?:\?|$)`)

func replaceExtInURL(rawURL, ext string) string {
	return extInURL.ReplaceAllStringFunc(rawURL, func(m string) string {
		if strings.HasSuffix(m, "?") {
			return "." + ext + "?"
		}
		return "." + ext
	})
}

func replaceExtInPath(path, ext string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + "." + ext
}

func uniqueExts(first string, rest []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(rest)+1)
	if first != "" {
		seen[first] = true
		out = append(out, first)
	}
	for _, e := range rest {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}

func pathExistsAnyExt(dir, base string) bool {
	for _, ext := range []string{"jpg", "png"} {
		if _, err := os.Stat(filepath.Join(dir, base+"."+ext)); err == nil {
			return true
		}
	}
	return false
}

func findExistingName(dir, base string) string {
	for _, ext := range []string{"jpg", "png"} {
		name := base + "." + ext
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return name
		}
	}
	return base + ".jpg"
}
