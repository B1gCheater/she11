package commander

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"she11/src/shared/fileinspect"
	"she11/src/shared/filetransfer"
	"she11/src/shared/proto"
)

// The editor never streams the whole file to the browser. A remote file is
// "staged" once (downloaded to a commander-host temp file), then the browser
// pages through it and submits only the pages it changed. Saving rebuilds the
// staged file by replacing the changed byte ranges in order, then uploads it
// with the existing file_put path. No protocol, relay or client changes are
// involved.

const (
	editorSampleBytes  = 64 << 10
	editorMaxSaveBytes = 64 << 20

	// stageStallTimeout bounds how long a staging download may go without a
	// byte of progress before the WebUI aborts it. The general transfer idle
	// timeout can be minutes (it also serves CLI downloads), which is far too
	// long for a browser spinner.
	stageStallTimeout = 20 * time.Second
)

type editorPageBound struct {
	Start     int64 `json:"start"`
	End       int64 `json:"end"`
	LineStart int   `json:"line_start"`
	LineEnd   int   `json:"line_end"`
}

type webUIStage struct {
	mu          sync.Mutex
	id          string
	dir         string
	contentPath string
	clientID    string
	remotePath  string
	size        int64
	sha256      string
	mtime       int64
	mode        string
	eol         string
	pageBytes   int64
	pages       []editorPageBound
	createdAt   time.Time
	lastUsed    time.Time
}

func (s *webUIStage) touch() { s.lastUsed = time.Now() }

func (s *webUIStage) meta() map[string]interface{} {
	return map[string]interface{}{
		"stage_id":   s.id,
		"client_id":  s.clientID,
		"path":       s.remotePath,
		"size":       s.size,
		"sha256":     s.sha256,
		"mtime":      s.mtime,
		"mode":       s.mode,
		"eol":        s.eol,
		"pages":      len(s.pages),
		"page_bytes": s.pageBytes,
		"created_at": s.createdAt.Unix(),
	}
}

type webUIStages struct {
	mu   sync.Mutex
	root string
	m    map[string]*webUIStage
}

func newWebUIStages() *webUIStages {
	return &webUIStages{
		root: filepath.Join(os.TempDir(), "she11-webui-stage"),
		m:    map[string]*webUIStage{},
	}
}

func randomStageID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("stage-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func (s *webUIStages) put(st *webUIStage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[st.id] = st
}

func (s *webUIStages) get(id string) *webUIStage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[id]
}

func (s *webUIStages) remove(id string) {
	s.mu.Lock()
	st := s.m[id]
	delete(s.m, id)
	s.mu.Unlock()
	if st != nil {
		_ = os.RemoveAll(st.dir)
	}
}

func (s *webUIStages) closeAll() {
	s.mu.Lock()
	stages := make([]*webUIStage, 0, len(s.m))
	for _, st := range s.m {
		stages = append(stages, st)
	}
	s.m = map[string]*webUIStage{}
	s.mu.Unlock()
	for _, st := range stages {
		_ = os.RemoveAll(st.dir)
	}
}

// cleanup drops stages that have not been touched for ttl. Returns the bytes
// freed so callers can log if they want to.
func (s *webUIStages) cleanup(ttl time.Duration) int64 {
	cutoff := time.Now().Add(-ttl)
	s.mu.Lock()
	var dead []*webUIStage
	for id, st := range s.m {
		if st.lastUsed.Before(cutoff) {
			dead = append(dead, st)
			delete(s.m, id)
		}
	}
	s.mu.Unlock()
	var freed int64
	for _, st := range dead {
		freed += st.size
		_ = os.RemoveAll(st.dir)
	}
	return freed
}

// ensureQuota evicts the least recently used stages until incoming bytes fit
// under quota. The id of the stage being created (if any) is never evicted.
func (s *webUIStages) ensureQuota(quota, incoming int64, keepID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total int64
	for _, st := range s.m {
		total += st.size
	}
	if quota <= 0 || total+incoming <= quota {
		return nil
	}
	type victim struct {
		id   string
		used time.Time
		size int64
	}
	var all []victim
	for id, st := range s.m {
		if id == keepID {
			continue
		}
		// Never evict a stage that was used recently: that is almost
		// certainly an open editor tab and killing it would lose work.
		if time.Since(st.lastUsed) < 5*time.Minute {
			continue
		}
		all = append(all, victim{id: id, used: st.lastUsed, size: st.size})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].used.Before(all[j].used) })
	var dead []string
	for _, v := range all {
		if total+incoming <= quota {
			break
		}
		total -= v.size
		dead = append(dead, v.id)
	}
	if total+incoming > quota {
		return fmt.Errorf("editor staging quota exceeded: need %d bytes, quota %d", incoming, quota)
	}
	for _, id := range dead {
		if st := s.m[id]; st != nil {
			delete(s.m, id)
			go os.RemoveAll(st.dir)
		}
	}
	return nil
}

// stageJanitor lazily expires stale staging directories. Stage files can be
// large, so this runs for the lifetime of the WebUI process.
func (w *WebUI) stageJanitor() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-w.done:
			return
		case <-t.C:
			cfg := w.store.Snapshot().Editor
			w.stages.cleanup(time.Duration(cfg.StageTTLMin) * time.Minute)
		}
	}
}

func (w *WebUI) handleFileStage(rw http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client_id")
	path := r.URL.Query().Get("path")
	if clientID == "" || path == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client_id and path are required"))
		return
	}
	cfg := w.store.Snapshot().Editor
	maxBytes := cfg.MaxFileMB << 20

	ctx := r.Context()
	_, c, servers, kind := w.fileCtx(r)

	stat, err := c.statRemote(servers, clientID, path, kind, ctx)
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	if stat.Entry.Kind == proto.KindDir {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("directories cannot be edited; download the folder as an archive instead"))
		return
	}
	if stat.Entry.Kind != proto.KindFile {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("%s is not a regular file", path))
		return
	}
	if stat.Entry.Size > maxBytes {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf(
			"file is %d bytes; editor limit is %d MB (raise editor.max_file_mb in she11_webui.json or download it)",
			stat.Entry.Size, cfg.MaxFileMB))
		return
	}
	if err := w.stages.ensureQuota(cfg.StageQuotaMB<<20, stat.Entry.Size, ""); err != nil {
		writeAPIError(rw, http.StatusInsufficientStorage, err)
		return
	}

	// Cheap binary pre-check before downloading a potentially huge file.
	if _, data, err := c.inspectFile(servers, clientID, proto.ModeFileRead, path, InspectOptions{
		MaxBytes: 8192, ProtoKind: kind, Context: ctx,
	}); err == nil {
		var rr fileinspect.ReadResult
		if json.Unmarshal(data, &rr) == nil && rr.Encoding == "base64" {
			writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("binary file detected; download it instead of editing"))
			return
		}
	}

	jobID := w.jobs.createWithID(r.URL.Query().Get("job_id"))
	ctx, cancel := context.WithCancel(ctx)
	w.jobs.setCancel(jobID, cancel)
	defer w.jobs.setCancel(jobID, nil)
	defer cancel()

	id := randomStageID()
	dir := filepath.Join(w.stages.root, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	contentPath := filepath.Join(dir, "content")

	d := w.store.Snapshot()
	opts := TransferOptions{
		Compress:    d.Transfer.Compress,
		ZstdLevel:   d.Transfer.ZstdLevel,
		Rate:        d.Transfer.Rate,
		Quiet:       true,
		Context:     ctx,
		ProtoKind:   kind,
		IdleTimeout: time.Duration(d.Transfer.IdleTimeout) * time.Second,
	}
	// A remote stream can sit half-open after its payload has arrived (dead
	// client link, lost stream close). Without this, the browser stays on
	// "100%" until the much longer transfer idle timeout expires.
	var stalled atomic.Bool
	watchdog := newStallWatchdog(stageStallTimeout, func() {
		stalled.Store(true)
		cancel()
	})
	defer watchdog.Stop()
	started := time.Now()
	progress := func(done, total int64) {
		w.jobs.update(jobID, func(j *webUIJob) { j.Done, j.Total = done, total })
		watchdog.Kick()
	}
	if _, err := c.transferDownload(servers, clientID, path, contentPath, opts, filetransfer.ProgressFunc(progress)); err != nil {
		watchdog.Stop()
		_ = os.RemoveAll(dir)
		status := "failed"
		msg := err.Error()
		switch {
		case stalled.Load():
			msg = fmt.Sprintf("staging stalled: no data from the client for %s", stageStallTimeout)
			log.Printf("webui: stage %s (%s from %s): %s", jobID, path, clientID, msg)
		case errors.Is(err, ErrCancelled) || ctx.Err() != nil:
			status = "cancelled"
		}
		w.jobs.update(jobID, func(j *webUIJob) { j.Status, j.Error = status, msg })
		writeAPIError(rw, http.StatusBadRequest, errors.New(msg))
		return
	}
	watchdog.Stop()
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		log.Printf("webui: stage %s (%s from %s) finished in %s", jobID, path, clientID, elapsed.Round(time.Millisecond))
	}

	size, sum, err := fileInfo(contentPath)
	if err != nil {
		_ = os.RemoveAll(dir)
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	if binary, err := looksLikeBinaryFile(contentPath); err != nil {
		_ = os.RemoveAll(dir)
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	} else if binary {
		_ = os.RemoveAll(dir)
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("binary file detected; download it instead of editing"))
		return
	}
	pages, err := buildEditorPages(contentPath, cfg.PageBytes)
	if err != nil {
		_ = os.RemoveAll(dir)
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	eol := detectEOL(contentPath)

	now := time.Now()
	st := &webUIStage{
		id: id, dir: dir, contentPath: contentPath,
		clientID: clientID, remotePath: path,
		size: size, sha256: sum, mtime: stat.Entry.MTime, mode: stat.Entry.Mode,
		eol: eol, pageBytes: cfg.PageBytes, pages: pages,
		createdAt: now, lastUsed: now,
	}
	w.stages.put(st)
	w.jobs.update(jobID, func(j *webUIJob) {
		j.Status, j.Done, j.Total, j.SHA256 = "done", size, size, sum
	})
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "result": st.meta(), "job": jobID})
}

func (w *WebUI) handleStagePage(rw http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	page, _ := parseIntDefault(r.URL.Query().Get("page"), 0)
	st := w.stages.get(id)
	if st == nil {
		writeAPIError(rw, http.StatusNotFound, fmt.Errorf("stage %q not found or expired", id))
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.touch()
	if page < 0 {
		page = 0
	}
	if page >= len(st.pages) {
		page = len(st.pages) - 1
	}
	if page < 0 {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("file is empty"))
		return
	}
	b := st.pages[page]
	text, err := readRange(st.contentPath, b.Start, b.End)
	if err != nil {
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	if !utf8.Valid(text) {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("page is not valid UTF-8; edit this file with a binary-safe tool"))
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "result": map[string]interface{}{
		"stage_id":   st.id,
		"page":       page,
		"pages":      len(st.pages),
		"start":      b.Start,
		"end":        b.End,
		"line_start": b.LineStart,
		"line_end":   b.LineEnd,
		"text":       string(text),
		"size":       st.size,
		"sha256":     st.sha256,
		"eol":        st.eol,
	}})
}

type stageEdit struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Text  string `json:"text"`
}

type stageSaveRequest struct {
	Pages []stageEdit `json:"pages"`
	Force bool        `json:"force"`
}

func (w *WebUI) handleStageSave(rw http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	st := w.stages.get(id)
	if st == nil {
		writeAPIError(rw, http.StatusNotFound, fmt.Errorf("stage %q not found or expired", id))
		return
	}
	var req stageSaveRequest
	if err := decodeJSON(r, &req); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	if len(req.Pages) == 0 {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("no changed pages submitted"))
		return
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	st.touch()

	if err := validateEdits(st, req.Pages); err != nil {
		writeAPIError(rw, http.StatusConflict, err)
		return
	}

	ctx := r.Context()
	_, c, servers, kind := w.fileCtx(r)

	// Refuse to overwrite a file that changed on the remote since staging.
	// The browser can resend with force=true after asking the operator.
	if !req.Force {
		if stat, err := c.statRemote(servers, st.clientID, st.remotePath, kind, ctx); err == nil {
			if stat.Entry.Size != st.size || stat.Entry.MTime != st.mtime {
				writeJSON(rw, http.StatusConflict, map[string]interface{}{
					"ok": false, "code": "remote_changed",
					"error": fmt.Sprintf("remote file changed since it was opened (size %d→%d, mtime %d→%d)",
						st.size, stat.Entry.Size, st.mtime, stat.Entry.MTime),
				})
				return
			}
		}
	}

	tmp := st.contentPath + ".save"
	if err := rebuildFile(st.contentPath, tmp, st.size, req.Pages); err != nil {
		_ = os.Remove(tmp)
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	newSize, newSum, err := fileInfo(tmp)
	if err != nil {
		_ = os.Remove(tmp)
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	newPages, err := buildEditorPages(tmp, st.pageBytes)
	if err != nil {
		_ = os.Remove(tmp)
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	newEOL := detectEOL(tmp)

	d := w.store.Snapshot()
	opts := TransferOptions{
		Compress:    d.Transfer.Compress,
		ZstdLevel:   d.Transfer.ZstdLevel,
		Rate:        d.Transfer.Rate,
		Overwrite:   true,
		Preserve:    true,
		Quiet:       true,
		Context:     ctx,
		ProtoKind:   kind,
		IdleTimeout: time.Duration(d.Transfer.IdleTimeout) * time.Second,
	}
	// Upload the rebuilt copy before replacing the staged file, so a failed
	// transfer leaves the editor's view and the remote in sync.
	if _, err := c.transferUpload(servers, st.clientID, tmp, st.remotePath, opts, nil); err != nil {
		_ = os.Remove(tmp)
		writeAPIError(rw, http.StatusBadGateway, fmt.Errorf("upload failed: %w", err))
		return
	}
	if err := os.Rename(tmp, st.contentPath); err != nil {
		_ = os.Remove(tmp)
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}

	st.size, st.sha256, st.pages, st.eol = newSize, newSum, newPages, newEOL
	if stat, err := c.statRemote(servers, st.clientID, st.remotePath, kind, ctx); err == nil {
		st.mtime = stat.Entry.MTime
		st.mode = stat.Entry.Mode
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "result": st.meta()})
}

func (w *WebUI) handleStageReload(rw http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	st := w.stages.get(id)
	if st == nil {
		writeAPIError(rw, http.StatusNotFound, fmt.Errorf("stage %q not found or expired", id))
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.touch()

	ctx := r.Context()
	_, c, servers, kind := w.fileCtx(r)
	tmp := st.contentPath + ".reload"
	_ = os.Remove(tmp)
	d := w.store.Snapshot()
	opts := TransferOptions{
		Compress:    d.Transfer.Compress,
		ZstdLevel:   d.Transfer.ZstdLevel,
		Rate:        d.Transfer.Rate,
		Quiet:       true,
		Context:     ctx,
		ProtoKind:   kind,
		IdleTimeout: time.Duration(d.Transfer.IdleTimeout) * time.Second,
	}
	if _, err := c.transferDownload(servers, st.clientID, st.remotePath, tmp, opts, nil); err != nil {
		_ = os.Remove(tmp)
		writeAPIError(rw, http.StatusBadGateway, err)
		return
	}
	if err := os.Rename(tmp, st.contentPath); err != nil {
		_ = os.Remove(tmp)
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	size, sum, err := fileInfo(st.contentPath)
	if err != nil {
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	pages, err := buildEditorPages(st.contentPath, st.pageBytes)
	if err != nil {
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	st.size, st.sha256, st.pages, st.eol = size, sum, pages, detectEOL(st.contentPath)
	if stat, err := c.statRemote(servers, st.clientID, st.remotePath, kind, ctx); err == nil {
		st.mtime = stat.Entry.MTime
		st.mode = stat.Entry.Mode
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "result": st.meta()})
}

func (w *WebUI) handleStageDelete(rw http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("id is required"))
		return
	}
	w.stages.remove(id)
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true})
}

// statRemote fetches a structured file_stat result for path.
func (c *Commander) statRemote(servers []ServerConf, clientID, path, kind string, ctx context.Context) (*fileinspect.StatResult, error) {
	_, data, err := c.inspectFile(servers, clientID, proto.ModeFileStat, path, InspectOptions{
		ProtoKind: kind, Context: ctx,
	})
	if err != nil {
		return nil, err
	}
	var st fileinspect.StatResult
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("bad file_stat response: %w", err)
	}
	return &st, nil
}

func parseIntDefault(s string, def int) (int, error) {
	if strings.TrimSpace(s) == "" {
		return def, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def, err
	}
	return n, nil
}

func fileInfo(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func readRange(path string, start, end int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if end < start {
		return nil, fmt.Errorf("invalid range %d..%d", start, end)
	}
	buf := make([]byte, end-start)
	if len(buf) == 0 {
		return buf, nil
	}
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return nil, err
	}
	return buf, nil
}

// looksLikeBinaryFile samples the head of a file. NUL bytes, invalid UTF-8
// and UTF-16 BOMs all disqualify the editor (the browser would corrupt them).
func looksLikeBinaryFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, editorSampleBytes)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false, err
	}
	buf = buf[:n]
	if len(buf) >= 2 {
		if (buf[0] == 0xFF && buf[1] == 0xFE) || (buf[0] == 0xFE && buf[1] == 0xFF) {
			return true, nil
		}
	}
	for _, b := range buf {
		if b == 0 {
			return true, nil
		}
	}
	if utf8.Valid(buf) {
		return false, nil
	}
	// A sample may be cut mid-rune. Only a trailing *valid prefix* of a
	// multi-byte rune is forgivable; any other invalid byte means binary.
	i := 0
	for i < len(buf) {
		r, size := utf8.DecodeRune(buf[i:])
		if r == utf8.RuneError && size == 1 {
			if truncatedRunePrefix(buf[i:]) {
				return false, nil
			}
			return true, nil
		}
		i += size
	}
	return false, nil
}

// truncatedRunePrefix reports whether p is an incomplete but otherwise valid
// start of a UTF-8 sequence (the sample simply ended too early).
func truncatedRunePrefix(p []byte) bool {
	if len(p) == 0 || len(p) >= 4 {
		return false
	}
	want := 0
	switch b := p[0]; {
	case b >= 0xC2 && b <= 0xDF:
		want = 2
	case b >= 0xE0 && b <= 0xEF:
		want = 3
	case b >= 0xF0 && b <= 0xF4:
		want = 4
	default:
		return false
	}
	if len(p) >= want {
		return false
	}
	for _, c := range p[1:] {
		if c < 0x80 || c > 0xBF {
			return false
		}
	}
	return true
}

// detectEOL inspects the first newline. Mixed endings keep whatever the first
// line uses; edits are normalised to it on save only inside changed pages.
func detectEOL(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return "lf"
	}
	defer f.Close()
	buf := make([]byte, editorSampleBytes)
	n, _ := io.ReadFull(f, buf)
	buf = buf[:n]
	i := 0
	for i < len(buf) {
		if buf[i] == '\n' {
			if i > 0 && buf[i-1] == '\r' {
				return "crlf"
			}
			return "lf"
		}
		i++
	}
	return "lf"
}

// buildEditorPages splits a file into line-aligned byte windows. A page never
// starts mid-line unless a single line exceeds 2*pageBytes, in which case it
// is hard-split to keep memory bounded.
func buildEditorPages(path string, pageBytes int64) ([]editorPageBound, error) {
	if pageBytes < 4096 {
		pageBytes = 4096
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size == 0 {
		return []editorPageBound{{Start: 0, End: 0, LineStart: 1, LineEnd: 1}}, nil
	}

	br := bufio.NewReaderSize(f, 64<<10)
	var pages []editorPageBound
	var pageStart int64
	pageLine := 1
	line := 1
	var cur int64
	endsNL := false

	for {
		seg, rerr := br.ReadSlice('\n')
		n := int64(len(seg))
		if n > 0 {
			cur += n
			endsNL = rerr == nil
			if rerr == nil {
				line++
			}
		}
		if rerr != nil && rerr != bufio.ErrBufferFull && rerr != io.EOF {
			return nil, rerr
		}
		atEOF := rerr == io.EOF
		if cur >= pageBytes && (endsNL || cur >= 2*pageBytes || atEOF) {
			end := pageStart + cur
			lastLine := line
			if endsNL {
				lastLine = line - 1
			}
			if lastLine < pageLine {
				lastLine = pageLine
			}
			pages = append(pages, editorPageBound{Start: pageStart, End: end, LineStart: pageLine, LineEnd: lastLine})
			pageStart = end
			pageLine = line
			cur = 0
			endsNL = false
		}
		if atEOF {
			break
		}
	}
	if pageStart < size {
		lastLine := line
		if endsNL {
			lastLine = line - 1
		}
		if lastLine < pageLine {
			lastLine = pageLine
		}
		pages = append(pages, editorPageBound{Start: pageStart, End: size, LineStart: pageLine, LineEnd: lastLine})
	}
	if len(pages) == 0 {
		pages = append(pages, editorPageBound{Start: 0, End: size, LineStart: 1, LineEnd: 1})
	}
	return pages, nil
}

// validateEdits requires every submitted range to exactly match a page that
// was produced by the current index. That prevents stale tabs from blindly
// overwriting arbitrary regions after a save changed the layout.
func validateEdits(st *webUIStage, edits []stageEdit) error {
	if len(edits) > len(st.pages) {
		return fmt.Errorf("more edited pages than exist")
	}
	known := make(map[[2]int64]bool, len(st.pages))
	for _, p := range st.pages {
		known[[2]int64{p.Start, p.End}] = true
	}
	prevEnd := int64(-1)
	var total int64
	for _, e := range edits {
		if e.Start < 0 || e.End < e.Start || e.End > st.size {
			return fmt.Errorf("page range %d..%d is outside the file", e.Start, e.End)
		}
		if e.Start < prevEnd {
			return fmt.Errorf("page ranges overlap or are not sorted")
		}
		if !known[[2]int64{e.Start, e.End}] {
			return fmt.Errorf("page %d..%d is stale; reload the file", e.Start, e.End)
		}
		prevEnd = e.End
		total += int64(len(e.Text))
	}
	if total > editorMaxSaveBytes {
		return fmt.Errorf("edited pages exceed the %d MB save limit", editorMaxSaveBytes>>20)
	}
	return nil
}

// rebuildFile streams src to dst, replacing the requested ranges. Copying in
// order keeps memory flat even for very large files.
func rebuildFile(src, dst string, size int64, edits []stageEdit) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	var off int64
	for _, e := range edits {
		if e.Start > off {
			if _, err := io.CopyN(out, in, e.Start-off); err != nil {
				return fail(err)
			}
			off = e.Start
		}
		if _, err := io.WriteString(out, e.Text); err != nil {
			return fail(err)
		}
		if e.End > off {
			if _, err := io.CopyN(io.Discard, in, e.End-off); err != nil {
				return fail(err)
			}
			off = e.End
		}
	}
	if off < size {
		if _, err := io.CopyN(out, in, size-off); err != nil {
			return fail(err)
		}
	}
	if err := out.Sync(); err != nil {
		return fail(err)
	}
	return out.Close()
}
