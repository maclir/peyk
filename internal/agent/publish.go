package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/maclir/peyk/internal/session"
	"github.com/maclir/peyk/internal/store"
)

// PublishRequest is what `peyk publish` sends to the running agent. It carries
// either HTML to render or a named File to download.
type PublishRequest struct {
	Dir      string `json:"dir"`
	Title    string `json:"title"`
	HTML     string `json:"html,omitempty"`
	File     []byte `json:"file,omitempty"`
	Filename string `json:"filename,omitempty"`
	New      bool   `json:"new,omitempty"`
}

// PublishResponse is what the agent answers `peyk publish` with.
type PublishResponse struct {
	ID    string `json:"id,omitempty"`
	URL   string `json:"url,omitempty"`
	Error string `json:"error,omitempty"`
}

// PublishCall pairs a publish request with the channel waiting for its answer.
type PublishCall struct {
	Req   PublishRequest
	Reply chan PublishResponse
}

const publishTimeout = 30 * time.Second

// ServePublish handles `peyk publish` requests over ln until ctx ends.
func ServePublish(ctx context.Context, ln net.Listener, out chan<- PublishCall) {
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handlePublishConn(ctx, conn, out)
	}
}

func handlePublishConn(ctx context.Context, conn net.Conn, out chan<- PublishCall) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(publishTimeout))
	var req PublishRequest
	// JSON escapes HTML and carries a file as base64, so the request is larger
	// than the document it holds.
	limited := io.LimitReader(conn, 2*store.MaxPrototypeBytes+64<<10)
	if err := json.NewDecoder(limited).Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(PublishResponse{Error: fmt.Sprintf("decode publish request: %v", err)})
		return
	}
	reply := make(chan PublishResponse, 1)
	select {
	case out <- PublishCall{Req: req, Reply: reply}:
	case <-ctx.Done():
		_ = json.NewEncoder(conn).Encode(PublishResponse{Error: "agent stopped"})
		return
	}
	select {
	case resp := <-reply:
		_ = json.NewEncoder(conn).Encode(resp)
	case <-ctx.Done():
		_ = json.NewEncoder(conn).Encode(PublishResponse{Error: "agent stopped"})
	}
}

// Publish sends req to a running agent listening on socketPath.
func Publish(ctx context.Context, socketPath string, req PublishRequest) (PublishResponse, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return PublishResponse{}, fmt.Errorf("connect to peyk agent (%s): %w", socketPath, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(publishTimeout))
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return PublishResponse{}, fmt.Errorf("send publish request: %w", err)
	}
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	var resp PublishResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return PublishResponse{}, fmt.Errorf("read publish response: %w", err)
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

// ValidatePrototypeHTML checks that html fits in Firestore and is valid UTF-8.
func ValidatePrototypeHTML(body string) error {
	if strings.TrimSpace(body) == "" {
		return errors.New("prototype HTML is empty")
	}
	if len(body) > store.MaxPrototypeBytes {
		return fmt.Errorf("prototype HTML is %d bytes, over the %d-byte limit", len(body), store.MaxPrototypeBytes)
	}
	if !utf8.ValidString(body) {
		return errors.New("prototype HTML must be valid UTF-8")
	}
	return nil
}

// Validate checks that r carries one document that fits in Firestore.
func (r PublishRequest) Validate() error {
	if r.Filename == "" && len(r.File) == 0 {
		return ValidatePrototypeHTML(r.HTML)
	}
	switch {
	case r.HTML != "":
		return errors.New("publish either HTML or a file, not both")
	case r.Filename == "":
		return errors.New("file has no name")
	case len(r.File) == 0:
		return errors.New("file is empty")
	case len(r.File) > store.MaxPrototypeBytes:
		return fmt.Errorf("file is %d bytes, over the %d-byte limit", len(r.File), store.MaxPrototypeBytes)
	}
	return nil
}

// hostedFileID returns the id of the file s published as filename, or "". One
// conversation can publish several files, so the name tells them apart.
func hostedFileID(s session.Snapshot, filename string) string {
	for _, p := range s.Prototypes {
		if id, ok := strings.CutPrefix(p.URL, "/p/"); ok && p.Kind == session.PrototypeFile && p.Filename == filename {
			return id
		}
	}
	return ""
}

func newPrototypeID() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

var htmlTitleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// ExtractHTMLTitle picks the document's <title>, falling back to fallback or "Prototype".
func ExtractHTMLTitle(body, fallback string) string {
	if m := htmlTitleRe.FindStringSubmatch(body); m != nil {
		if t := strings.Join(strings.Fields(html.UnescapeString(m[1])), " "); t != "" {
			return t
		}
	}
	if t := strings.TrimSpace(fallback); t != "" {
		return t
	}
	return "Prototype"
}

func (a *Agent) handlePublish(ctx context.Context, req PublishRequest) PublishResponse {
	if err := req.Validate(); err != nil {
		return PublishResponse{Error: err.Error()}
	}
	// Refresh before matching so a newly started or cleared conversation has
	// its transcript id before we look up or record its prototype.
	if a.Collect != nil {
		if err := a.Refresh(ctx); err != nil {
			a.Log.Printf("publish refresh: %v", err)
		}
	}
	s, matched := matchSessionDir(a.sessions, req.Dir)
	title, kind := strings.TrimSpace(req.Title), session.PrototypeHTML
	if req.Filename != "" {
		kind = session.PrototypeFile
		if title == "" {
			title = req.Filename
		}
	}
	if title == "" {
		title = ExtractHTMLTitle(req.HTML, "")
	}
	var id string
	switch {
	case req.New || !matched || s.Transcript.ID == "":
	case kind == session.PrototypeFile:
		id = hostedFileID(s, req.Filename)
	case a.LatestPrototype != nil:
		id = a.LatestPrototype(s.Transcript.ID)
	}
	if id == "" {
		var err error
		id, err = newPrototypeID()
		if err != nil {
			return PublishResponse{Error: fmt.Sprintf("generate prototype id: %v", err)}
		}
	}
	pathURL := "/p/" + id
	now := a.Now()
	doc := store.Prototype{
		HTML:      req.HTML,
		File:      req.File,
		Filename:  req.Filename,
		Title:     title,
		Kind:      kind,
		CreatedAt: now,
	}
	if err := a.Store.Put(ctx, store.Prototypes, id, doc); err != nil {
		return PublishResponse{Error: err.Error()}
	}
	if matched && s.Transcript.ID != "" && a.RecordPrototype != nil {
		proto := session.Prototype{URL: pathURL, Title: title, Kind: kind, Filename: req.Filename, At: now}
		if err := a.RecordPrototype(s.Transcript.ID, proto); err != nil {
			return PublishResponse{Error: fmt.Sprintf("record prototype: %v", err)}
		}
		if a.Collect != nil {
			if err := a.Refresh(ctx); err != nil {
				a.Log.Printf("publish republish: %v", err)
			}
		}
	}
	outURL := pathURL
	if a.Commands != nil && a.Commands.Origin != "" {
		outURL = strings.TrimRight(a.Commands.Origin, "/") + pathURL
	}
	return PublishResponse{ID: id, URL: outURL}
}

func matchSessionDir(sessions map[string]session.Snapshot, dir string) (session.Snapshot, bool) {
	if dir == "" {
		return session.Snapshot{}, false
	}
	target := canonicalDir(dir)
	var best session.Snapshot
	bestLen := -1
	for _, s := range sessions {
		if s.Path == "" {
			continue
		}
		base := canonicalDir(s.Path)
		if (target == base || strings.HasPrefix(target, base+string(filepath.Separator))) && len(base) > bestLen {
			best, bestLen = s, len(base)
		}
	}
	return best, bestLen >= 0
}

func canonicalDir(dir string) string {
	clean := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	return clean
}
