package downloader

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func (s *Service) FetchArtwork(id, cookie string, proxyPort int) (map[string]any, error) {
	id = normalizeArtworkID(id)
	if id == "" {
		return nil, fmt.Errorf("无效的作品 ID")
	}
	return s.fetchPixivJSON("https://www.pixiv.net/ajax/illust/"+url.PathEscape(id)+"?lang=zh", cookie, proxyPort)
}

func (s *Service) FetchUgoiraMeta(id, cookie string, proxyPort int) (map[string]any, error) {
	id = normalizeArtworkID(id)
	if id == "" {
		return nil, fmt.Errorf("无效的作品 ID")
	}
	return s.fetchPixivJSON("https://www.pixiv.net/ajax/illust/"+url.PathEscape(id)+"/ugoira_meta?lang=zh", cookie, proxyPort)
}

func (s *Service) fetchPixivJSON(rawURL, cookie string, proxyPort int) (map[string]any, error) {
	client, _, err := s.httpClient(proxyPort)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://www.pixiv.net/")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("pixiv 返回 HTTP %d", resp.StatusCode)
	}
	data, err := decodeJSON(body)
	if err != nil {
		return nil, err
	}
	if errFlag, _ := data["error"].(bool); errFlag {
		msg, _ := data["message"].(string)
		if msg == "" {
			msg = "Pixiv 接口错误"
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return data, nil
}

func normalizeArtworkID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	lower := strings.ToLower(id)
	for _, marker := range []string{"/artworks/", "/i/", "illust_id="} {
		if i := strings.Index(lower, marker); i >= 0 {
			rest := id[i+len(marker):]
			var b strings.Builder
			for _, r := range rest {
				if r < '0' || r > '9' {
					break
				}
				b.WriteRune(r)
			}
			return b.String()
		}
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return id
}

func IsArtworkID(id string) bool {
	return normalizeArtworkID(id) != "" && normalizeArtworkID(id) == strings.TrimSpace(id)
}

func illustBody(data map[string]any) (map[string]any, error) {
	body, ok := data["body"].(map[string]any)
	if !ok || body == nil {
		return nil, fmt.Errorf("illust 响应缺少 body")
	}
	return body, nil
}

func illustTypeOf(body map[string]any) int {
	switch v := body["illustType"].(type) {
	case float64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(v)
		return n
	case int:
		return v
	default:
		return -1
	}
}

func pageCountOf(body map[string]any) int {
	switch v := body["pageCount"].(type) {
	case float64:
		if int(v) > 0 {
			return int(v)
		}
	case json.Number:
		n, _ := v.Int64()
		if n > 0 {
			return int(n)
		}
	case string:
		n, _ := strconv.Atoi(v)
		if n > 0 {
			return n
		}
	case int:
		if v > 0 {
			return v
		}
	}
	return 1
}

func originalURLOf(body map[string]any) string {
	urls, _ := body["urls"].(map[string]any)
	if urls == nil {
		return ""
	}
	s, _ := urls["original"].(string)
	return strings.TrimSpace(s)
}

func titleOf(body map[string]any, fallback string) string {
	if t, _ := body["title"].(string); strings.TrimSpace(t) != "" {
		return strings.TrimSpace(t)
	}
	return fallback
}

func extractTags(body map[string]any) []string {
	tagsWrap, _ := body["tags"].(map[string]any)
	list, _ := tagsWrap["tags"].([]any)
	out := make([]string, 0, len(list))
	seen := map[string]struct{}{}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		tag, _ := m["tag"].(string)
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		key := strings.ToLower(tag)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, tag)
		if len(out) >= 20 {
			break
		}
	}
	return out
}
