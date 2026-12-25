package laptop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maclir/peyk/internal/session"
)

func published(at, url, title, version string) string {
	return `{"type":"user","timestamp":"` + at + `","toolUseResult":{"url":"` + url + `","path":"/tmp/p.html","artifact_id":"a-` + url[len(url)-1:] + `","title":"` + title + `","version":"` + version + `"}}`
}

func TestPrototypesFindsPublishedPagesNewestFirst(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	write := func(lines ...string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, l := range lines {
			if _, err := f.WriteString(l + "\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(
		published("2026-11-14T08:00:00Z", "https://claude.ai/artifact/A", "First draft", "1"),
		// A read of someone else's page carries no version.
		`{"type":"user","timestamp":"2026-11-14T08:01:00Z","toolUseResult":{"url":"https://claude.ai/artifact/R","artifact_id":"r","title":"Read"}}`,
		`{"type":"user","timestamp":"2026-11-14T08:02:00Z","toolUseResult":{"stdout":"artifact_id","stderr":""}}`,
		published("2026-11-14T08:03:00Z", "https://evil.example/artifact/E", "Elsewhere", "1"),
	)
	p := &Prototypes{}
	tr := session.Transcript{Dir: dir, ID: "s"}
	got := p.Find(tr)
	if len(got) != 1 || got[0].URL != "https://claude.ai/artifact/A" || got[0].Title != "First draft" {
		t.Fatalf("got %+v", got)
	}

	// Appended later: a second page, and a republish that renames the first.
	write(
		published("2026-11-14T09:00:00Z", "https://claude.ai/artifact/B", "Second", "1"),
		published("2026-11-14T09:30:00Z", "https://claude.ai/artifact/A", "Renamed", "2"),
	)
	got = p.Find(tr)
	if len(got) != 2 || got[0].Title != "Renamed" || got[1].URL != "https://claude.ai/artifact/B" {
		t.Fatalf("got %+v", got)
	}
	if !got[0].At.Equal(time.Date(2026, 11, 14, 9, 30, 0, 0, time.UTC)) {
		t.Fatalf("at = %v", got[0].At)
	}

	// A line still being written is read once it is complete.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	line := published("2026-11-14T10:00:00Z", "https://claude.ai/artifact/C", "Third", "1")
	f.WriteString(line[:20])
	f.Close()
	if got := p.Find(tr); len(got) != 2 {
		t.Fatalf("a partial line yields nothing yet: %+v", got)
	}
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(line[20:] + "\n")
	f.Close()
	if got := p.Find(tr); len(got) != 3 || got[0].Title != "Third" {
		t.Fatalf("got %+v", got)
	}

	if got := p.Find(session.Transcript{Dir: dir}); got != nil {
		t.Fatalf("without its own transcript a session has no prototypes: %+v", got)
	}
}

func TestPrototypesTellPagesFromDesignsAndOtherTypes(t *testing.T) {
	dir := t.TempDir()
	lines := []string{
		published("2026-11-14T08:00:00Z", "https://claude.ai/artifact/H", "Page", "1"),
		`{"type":"user","timestamp":"2026-11-14T08:01:00Z","toolUseResult":{"url":"https://claude.ai/artifact/D","artifact_id":"d","title":"Canvas","version":"1","type":{"url":"https://claude.ai/artifact/QKN21svewxgyPb6SYRqWnd","release":"r"}}}`,
		`{"type":"user","timestamp":"2026-11-14T08:02:00Z","toolUseResult":{"url":"https://claude.ai/artifact/S","artifact_id":"s","title":"Deck","version":"1","type":{"url":"https://claude.ai/artifact/8jTsAFQMFDb2oA8MsPJ2eL"}}}`,
	}
	data := ""
	for _, l := range lines {
		data += l + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, p := range (&Prototypes{}).Find(session.Transcript{Dir: dir, ID: "s"}) {
		kinds[p.Title] = p.Kind
	}
	want := map[string]string{"Page": session.PrototypeHTML, "Canvas": session.PrototypeDesign, "Deck": session.PrototypeOther}
	for title, kind := range want {
		if kinds[title] != kind {
			t.Errorf("%s: kind %q, want %q", title, kinds[title], kind)
		}
	}
}

func TestPrototypesFindsMCPPublishedPages(t *testing.T) {
	dir := t.TempDir()
	mcpLine := func(at, server, payload string) string {
		// payload is a JSON object string embedded inside an MCP text content block.
		return `{"type":"user","timestamp":"` + at + `","toolUseResult":[{"type":"text","text":` + payload + `},{"type":"text","text":"watch note"}],"mcpMeta":{"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"` + server + `","version":"0.2.0"}}}}`
	}
	lines := []string{
		mcpLine("2026-12-02T11:35:33Z", "artifacts", `"{\"slug\":\"ea092956\",\"title\":\"Bathroom Floorplan\",\"url\":\"https://claude.ai/artifact/VuBiS5\",\"version\":\"1796211332-7dd3\"}"`),
		// Republish updates the same URL's title and timestamp.
		mcpLine("2026-12-02T12:17:19Z", "artifacts", `"{\"slug\":\"ea092956\",\"title\":\"Bathroom Floorplan v2\",\"url\":\"https://claude.ai/artifact/VuBiS5\",\"version\":\"1796213839-d5f0\"}"`),
		// Design type identified by slug.
		mcpLine("2026-12-02T11:40:00Z", "artifacts", `"{\"slug\":\"d1\",\"title\":\"Design Canvas\",\"url\":\"https://claude.ai/artifact/Des1\",\"version\":\"1\",\"type\":{\"slug\":\"bcd2878f-a88d-4094-a616-8e39d8a5fd8a\"}}"`),
		// Another type identified by slug.
		mcpLine("2026-12-02T11:30:00Z", "artifacts", `"{\"slug\":\"s1\",\"title\":\"Slide Deck\",\"url\":\"https://claude.ai/artifact/Sld1\",\"version\":\"1\",\"type\":{\"slug\":\"3e9dc3d6-8a10-4143-ac0b-5af4f2b03a61\"}}"`),
		// Read without version is ignored.
		mcpLine("2026-12-02T11:50:00Z", "artifacts", `"{\"slug\":\"r1\",\"title\":\"Read Only\",\"url\":\"https://claude.ai/artifact/Read1\"}"`),
		// Same JSON shape from a different MCP server is ignored.
		mcpLine("2026-12-02T11:55:00Z", "slack", `"{\"slug\":\"x1\",\"title\":\"Spoofed\",\"url\":\"https://claude.ai/artifact/Spoof1\",\"version\":\"1\"}"`),
		// Non-claude.ai URL is ignored.
		mcpLine("2026-12-02T11:56:00Z", "artifacts", `"{\"slug\":\"e1\",\"title\":\"Evil\",\"url\":\"https://evil.example/artifact/E\",\"version\":\"1\"}"`),
	}
	data := ""
	for _, l := range lines {
		data += l + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	got := (&Prototypes{}).Find(session.Transcript{Dir: dir, ID: "s"})
	if len(got) != 3 {
		t.Fatalf("got %d prototypes: %+v", len(got), got)
	}
	if got[0].URL != "https://claude.ai/artifact/VuBiS5" || got[0].Title != "Bathroom Floorplan v2" || got[0].Kind != session.PrototypeHTML {
		t.Fatalf("got[0] = %+v", got[0])
	}
	if got[1].URL != "https://claude.ai/artifact/Des1" || got[1].Kind != session.PrototypeDesign {
		t.Fatalf("got[1] = %+v", got[1])
	}
	if got[2].URL != "https://claude.ai/artifact/Sld1" || got[2].Kind != session.PrototypeOther {
		t.Fatalf("got[2] = %+v", got[2])
	}
}

func TestPrototypesRecordsAndFindsSelfHostedPagesByConversation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prototypes.json")
	p := &Prototypes{Path: path}
	t1 := time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	if err := p.Record("conv-a", session.Prototype{URL: "/p/aaa", Title: "First", Kind: session.PrototypeHTML, At: t1}); err != nil {
		t.Fatal(err)
	}
	if err := p.Record("conv-a", session.Prototype{URL: "/p/bbb", Title: "Second", Kind: session.PrototypeHTML, At: t2}); err != nil {
		t.Fatal(err)
	}
	if err := p.Record("conv-b", session.Prototype{URL: "/p/ccc", Title: "Other", Kind: session.PrototypeHTML, At: t2}); err != nil {
		t.Fatal(err)
	}

	// A fresh Prototypes instance reads the persisted file across restarts.
	reloaded := &Prototypes{Path: path}
	got := reloaded.Find(session.Transcript{Tool: session.Antigravity, ID: "conv-a"})
	if len(got) != 2 || got[0].URL != "/p/bbb" || got[1].URL != "/p/aaa" {
		t.Fatalf("antigravity prototypes = %+v", got)
	}
	if other := reloaded.Find(session.Transcript{Tool: session.Antigravity, ID: "conv-b"}); len(other) != 1 || other[0].URL != "/p/ccc" {
		t.Fatalf("other conversation prototypes = %+v", other)
	}
	if empty := reloaded.Find(session.Transcript{Tool: session.Antigravity, ID: "conv-none"}); empty != nil {
		t.Fatalf("unrecorded conversation prototypes = %+v", empty)
	}

	hexID := "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	if err := reloaded.Record("conv-a", session.Prototype{URL: "/p/" + hexID, Title: "Hosted", Kind: session.PrototypeHTML, At: t2.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	fileURL := "/p/" + strings.Repeat("b2", 32)
	if err := reloaded.Record("conv-a", session.Prototype{URL: fileURL, Title: "CV", Kind: session.PrototypeFile, Filename: "cv.pdf", At: t2.Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.LatestHostedID("conv-a"); got != hexID {
		t.Fatalf("LatestHostedID = %q, want %q", got, hexID)
	}
	if got := reloaded.LatestHostedID("conv-none"); got != "" {
		t.Fatalf("LatestHostedID(missing) = %q", got)
	}
}
