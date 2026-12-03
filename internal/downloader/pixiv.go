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

// NormalizeArtworkID extracts a numeric Pixiv illust id from a bare id or artwork URL.
func NormalizeArtworkID(id string) string {
	return normalizeArtworkID(id)
}

// ArtworkIDFromImageURL extracts the illust id from an original/master pximg URL.
func ArtworkIDFromImageURL(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	if i := strings.IndexAny(rawURL, "?\r\n"); i >= 0 {
		rawURL = rawURL[:i]
	}
	base := rawURL
	if slash := strings.LastIndex(base, "/"); slash >= 0 {
		base = base[slash+1:]
	}
	// 152796799_p0.png / 152796799_p0_master1200.jpg
	if i := strings.Index(strings.ToLower(base), "_p"); i > 0 {
		id := base[:i]
		for _, r := range id {
			if r < '0' || r > '9' {
				return ""
			}
		}
		return id
	}
	return ""
}

func cookieHasPHPSESSID(cookie string) bool {
	lower := strings.ToLower(cookie)
	return strings.Contains(lower, "phpsessid=")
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
	if s, _ := urls["original"].(string); strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	// Restricted / incomplete cookies often omit original but still return master/regular.
	for _, key := range []string{"regular", "master", "small", "thumb", "mini"} {
		s, _ := urls[key].(string)
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if converted := masterToOriginalURL(s); converted != "" {
			return converted
		}
	}
	return ""
}

// masterToOriginalURL converts a pximg master/thumb URL into an img-original URL.
func masterToOriginalURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if i := strings.IndexAny(raw, "?\r\n"); i >= 0 {
		raw = raw[:i]
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "/img-original/") && strings.Contains(lower, "_p") {
		return raw
	}

	const marker = "/img/"
	idx := strings.Index(lower, marker)
	if idx < 0 {
		return ""
	}
	rest := raw[idx+len(marker):] // yyyy/mm/dd/hh/mm/ss/ID_pN[_master1200].ext
	file := rest
	if slash := strings.LastIndex(rest, "/"); slash >= 0 {
		file = rest[slash+1:]
		rest = rest[:slash+1] + "{{file}}"
	} else {
		rest = "{{file}}"
	}

	lowerFile := strings.ToLower(file)
	for _, suffix := range []string{"_master1200", "_square1200", "_custom1200"} {
		if i := strings.Index(lowerFile, suffix); i >= 0 {
			ext := ""
			if dot := strings.LastIndex(file, "."); dot > i {
				ext = file[dot:]
			} else {
				ext = ".jpg"
			}
			file = file[:i] + ext
			lowerFile = strings.ToLower(file)
			break
		}
	}
	if !strings.Contains(lowerFile, "_p") {
		return ""
	}
	// Prefer .png guess only when source already png; downloadImage also retries jpg/png.
	outFile := file
	pathRest := strings.Replace(rest, "{{file}}", outFile, 1)
	return "https://i.pximg.net/img-original/img/" + pathRest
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
