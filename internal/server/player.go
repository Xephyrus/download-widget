package server

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Xephyrus/download-widget/internal/db"
)

var ugoiraFrameFile = regexp.MustCompile(`(?i)^\d+\.(jpe?g|png|gif|webp)$`)

type ugoiraFrameView struct {
	File  string `json:"file"`
	Delay int    `json:"delay"`
}

type ugoiraAnimationBody struct {
	Src         string           `json:"src,omitempty"`
	OriginalSrc string           `json:"originalSrc,omitempty"`
	MimeType    string           `json:"mime_type,omitempty"`
	Character   string           `json:"character,omitempty"`
	FrameBase   string           `json:"frameBase"`
	Frames      []ugoiraFrameView `json:"frames"`
}

type ugoiraAnimationPayload struct {
	Error   bool                `json:"error"`
	Message string              `json:"message"`
	Body    ugoiraAnimationBody `json:"body"`
}

func (s *Server) handlePlayPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, err := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/play/"))
	if err != nil {
		id = ""
	}
	id = strings.Trim(strings.TrimSpace(id), "/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "无效的作品 ID", http.StatusNotFound)
		return
	}

	folder, err := s.store.GetFolder(id)
	if err != nil || folder == nil || folder.IllustType != db.IllustTypeUgoira {
		http.Error(w, "作品不存在或不是动图", http.StatusNotFound)
		return
	}

	payload := s.buildUgoiraAnimation(folder)
	title := folder.Title
	if title == "" {
		title = folder.Name
	}
	if title == "" {
		title = id
	}

	raw, err := os.ReadFile(filepath.Join(s.cfg.WebDir, "player.html"))
	if err != nil {
		http.Error(w, "page not found", http.StatusInternalServerError)
		return
	}
	page := string(raw)

	firstFrame := ""
	if len(payload.Body.Frames) > 0 {
		firstFrame = payload.Body.Frames[0].File
	}
	posterSrc := ""
	if firstFrame != "" {
		posterSrc = payload.Body.FrameBase + url.PathEscape(firstFrame)
	}

	animJSON, _ := json.Marshal(payload)
	page = injectSSR(page, "<!--SSR_ID_START-->", "<!--SSR_ID_END-->", html.EscapeString(id))
	page = injectSSR(page, "<!--SSR_TITLE_START-->", "<!--SSR_TITLE_END-->", html.EscapeString(title))
	page = injectSSR(page, "<!--SSR_POSTER_START-->", "<!--SSR_POSTER_END-->", html.EscapeString(posterSrc))
	page = injectSSR(page, "<!--SSR_ANIM_START-->", "<!--SSR_ANIM_END-->", string(animJSON))
	if tagsHTML, err := s.rend.renderString("folder_tags_panel", map[string]any{
		"ID":   id,
		"Tags": folder.Tags,
	}); err == nil {
		page = injectSSR(page, "<!--SSR_TAGS_START-->", "<!--SSR_TAGS_END-->", tagsHTML)
	}
	writeHTML(w, http.StatusOK, page)
}

func (s *Server) buildUgoiraAnimation(folder *db.Folder) ugoiraAnimationPayload {
	character := folder.Title
	if character == "" {
		character = folder.Name
	}
	if character == "" {
		character = folder.ID
	}

	body := ugoiraAnimationBody{
		MimeType:  "image/jpeg",
		Character: character,
		FrameBase: "/download/" + url.PathEscape(folder.ID) + "/",
		Frames:    nil,
	}

	if len(folder.Meta) > 0 {
		var meta map[string]any
		if json.Unmarshal(folder.Meta, &meta) == nil {
			if v, _ := meta["src"].(string); v != "" {
				body.Src = v
			}
			if v, _ := meta["originalSrc"].(string); v != "" {
				body.OriginalSrc = v
			}
			if v, _ := meta["mime_type"].(string); v != "" {
				body.MimeType = v
			}
			body.Frames = parseStoredFrames(meta["frames"])
		}
	}

	if len(body.Frames) == 0 {
		body.Frames = s.framesFromFolder(folder)
	}

	return ugoiraAnimationPayload{Body: body}
}

func parseStoredFrames(raw any) []ugoiraFrameView {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]ugoiraFrameView, 0, len(list))
	for _, item := range list {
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
		case string:
			n, _ := strconv.Atoi(v)
			delay = n
		}
		if delay < 1 {
			delay = 1
		}
		out = append(out, ugoiraFrameView{File: file, Delay: delay})
	}
	return out
}

func (s *Server) framesFromFolder(folder *db.Folder) []ugoiraFrameView {
	files, err := s.store.ListImageFiles(folder.ID)
	if err != nil {
		return nil
	}
	out := make([]ugoiraFrameView, 0, len(files))
	for _, name := range files {
		if !ugoiraFrameFile.MatchString(name) {
			continue
		}
		out = append(out, ugoiraFrameView{File: name, Delay: 50})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].File < out[j].File
	})
	return out
}
