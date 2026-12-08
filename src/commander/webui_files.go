package commander

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"she11/src/shared/filetransfer"
	"she11/src/shared/proto"
)

type webUIJob struct {
	Done   int64  `json:"done"`
	Total  int64  `json:"total"`
	Status string `json:"status"`
	SHA256 string `json:"sha256,omitempty"`
	Error  string `json:"error,omitempty"`

	cancel context.CancelFunc // set while the transfer is running
}

type webUIJobs struct {
	mu  sync.Mutex
	m   map[string]*webUIJob
	seq uint64
}

// flushWriter forwards bytes to the HTTP response and flushes after every
// write, so the browser starts receiving an archive immediately instead of
// after the whole transfer has been staged on the commander host.
type flushWriter struct {
	w io.Writer
	f http.Flusher
	n int64
}

func (s *flushWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	s.n += int64(n)
	if s.f != nil {
		s.f.Flush()
	}
	return n, err
}

func newWebUIJobs() *webUIJobs { return &webUIJobs{m: map[string]*webUIJob{}} }

func (j *webUIJobs) create() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.seq++
	id := fmt.Sprintf("job-%d", j.seq)
	j.m[id] = &webUIJob{Status: "running"}
	return id
}

// createWithID lets the browser choose the job id so it can start polling
// immediately after clicking download, before the response headers arrive.
func (j *webUIJobs) createWithID(id string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	if id == "" {
		j.seq++
		id = fmt.Sprintf("job-%d", j.seq)
	}
	j.m[id] = &webUIJob{Status: "running"}
	return id
}

func (j *webUIJobs) setCancel(id string, cancel context.CancelFunc) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if job := j.m[id]; job != nil {
		job.cancel = cancel
	}
}

func (j *webUIJobs) cancel(id string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	job := j.m[id]
	if job == nil || job.cancel == nil {
		return false
	}
	job.cancel()
	job.cancel = nil
	job.Status = "cancelled"
	return true
}

func (j *webUIJobs) update(id string, fn func(*webUIJob)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if job := j.m[id]; job != nil {
		fn(job)
	}
}

func (j *webUIJobs) get(id string) (*webUIJob, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.m[id]
	if !ok {
		return nil, false
	}
	cp := *job
	return &cp, true
}

// handleFileCancel stops a running download. The transfer handler owns the
// context, so cancelling here makes it return and mark the job cancelled.
func (w *WebUI) handleFileCancel(rw http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("id is required"))
		return
	}
	if !w.jobs.cancel(id) {
		writeAPIError(rw, http.StatusNotFound, fmt.Errorf("job %q is not running", id))
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "id": id, "status": "cancelled"})
}

func (w *WebUI) handleJob(rw http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	job, ok := w.jobs.get(id)
	if !ok {
		writeAPIError(rw, http.StatusNotFound, fmt.Errorf("job %q not found", id))
		return
	}
	writeJSON(rw, http.StatusOK, job)
}

func (w *WebUI) inspect(rw http.ResponseWriter, r *http.Request, mode string) {
	clientID := r.URL.Query().Get("client_id")
	path := r.URL.Query().Get("path")
	if clientID == "" || path == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client_id and path are required"))
		return
	}
	_, c, servers, kind := w.fileCtx(r)
	opts := InspectOptions{ProtoKind: kind, Context: r.Context()}
	switch mode {
	case proto.ModeFileList:
		opts.Offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
		opts.Limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
		if opts.Limit <= 0 || opts.Limit > 1000 {
			opts.Limit = 200
		}
	case proto.ModeFileRead:
		n, _ := strconv.ParseInt(r.URL.Query().Get("max_bytes"), 10, 64)
		opts.MaxBytes = n
		if opts.MaxBytes <= 0 || opts.MaxBytes > 1<<20 {
			opts.MaxBytes = 65536
		}
	}
	_, data, err := c.inspectFile(servers, clientID, mode, path, opts)
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	var payload interface{}
	if err := json.Unmarshal(data, &payload); err != nil {
		payload = map[string]interface{}{"raw": string(data)}
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "result": payload})
}

func (w *WebUI) handleFileList(rw http.ResponseWriter, r *http.Request) {
	w.inspect(rw, r, proto.ModeFileList)
}
func (w *WebUI) handleFileStat(rw http.ResponseWriter, r *http.Request) {
	w.inspect(rw, r, proto.ModeFileStat)
}
func (w *WebUI) handleFileRead(rw http.ResponseWriter, r *http.Request) {
	w.inspect(rw, r, proto.ModeFileRead)
}

func (w *WebUI) transferOptions(r *http.Request, q map[string]string) TransferOptions {
	d := w.store.Snapshot()
	opts := TransferOptions{
		Compress:    d.Transfer.Compress,
		ZstdLevel:   d.Transfer.ZstdLevel,
		Rate:        d.Transfer.Rate,
		Overwrite:   d.Transfer.Overwrite,
		Quiet:       true,
		Context:     r.Context(),
		ProtoKind:   w.transportKind(),
		IdleTimeout: time.Duration(d.Transfer.IdleTimeout) * time.Second,
	}
	if v := q["compress"]; v != "" {
		opts.Compress = v
	}
	if v := q["overwrite"]; v != "" {
		opts.Overwrite = v == "true" || v == "1"
	}
	return opts
}

func (w *WebUI) handleFileDelete(rw http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client_id")
	path := r.URL.Query().Get("path")
	if clientID == "" || path == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client_id and path are required"))
		return
	}
	_, c, servers, kind := w.fileCtx(r)
	res, err := c.Delete(servers, clientID, path, DeleteOptions{ProtoKind: kind, Context: r.Context()})
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "result": res})
}

// handleFileOp serves the client-local mkdir/rename/copy/move endpoints. The
// browser never downloads anything for these operations.
func (w *WebUI) handleFileOp(mode string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		clientID := r.URL.Query().Get("client_id")
		path := r.URL.Query().Get("path")
		dest := r.URL.Query().Get("dest")
		if clientID == "" || path == "" {
			writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client_id and path are required"))
			return
		}
		if mode != proto.ModeFileMkdir && dest == "" {
			writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("dest is required"))
			return
		}
		overwrite := r.URL.Query().Get("overwrite") == "1" || r.URL.Query().Get("overwrite") == "true"
		_, c, servers, kind := w.fileCtx(r)
		res, err := c.FileOp(servers, clientID, path, dest, mode, FileOpsOptions{
			ProtoKind: kind, Context: r.Context(), Overwrite: overwrite,
		})
		if err != nil {
			writeAPIError(rw, http.StatusBadRequest, err)
			return
		}
		writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "result": res})
	}
}

func (w *WebUI) handleFileDownload(rw http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client_id")
	remote := r.URL.Query().Get("path")
	if clientID == "" || remote == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client_id and path are required"))
		return
	}
	jobID := w.jobs.createWithID(r.URL.Query().Get("job_id"))
	ctx, cancel := context.WithCancel(r.Context())
	w.jobs.setCancel(jobID, cancel)
	defer w.jobs.setCancel(jobID, nil)
	defer cancel()

	_, c, servers, kind := w.fileCtx(r)
	// Determine the source kind before transferring: directories are kept as
	// a single archive stream, files are delivered with their original name.
	_, statData, statErr := c.inspectFile(servers, clientID, proto.ModeFileStat, remote,
		InspectOptions{ProtoKind: kind, Context: ctx})
	if statErr != nil {
		writeAPIError(rw, http.StatusBadRequest, statErr)
		return
	}
	var stat struct {
		Entry struct {
			Kind string `json:"kind"`
		} `json:"entry"`
	}
	_ = json.Unmarshal(statData, &stat)
	isDir := stat.Entry.Kind == proto.KindDir

	q := map[string]string{"compress": r.URL.Query().Get("compress")}
	opts := w.transferOptions(r, q)
	opts.Context = ctx
	opts.Raw = isDir

	// Set the filename before the first byte so the browser starts saving as
	// soon as the archive header arrives. The length is unknown while
	// streaming, so the response is chunked.
	ext := ""
	switch opts.Compress {
	case proto.CompressZstd:
		ext = ".zstd"
	case proto.CompressGzip:
		ext = ".gz"
	}
	name := remoteBaseName(remote)
	if name == "" {
		name = "download"
	}
	contentType := "application/octet-stream"
	if isDir {
		name += ".tar" + ext
		contentType = "application/x-tar"
	}
	stream := &flushWriter{w: rw}
	if f, ok := rw.(http.Flusher); ok {
		stream.f = f
	}
	opts.Writer = stream
	rw.Header().Set("Content-Type", contentType)
	rw.Header().Set("Content-Disposition", attachmentDisposition(name))
	rw.Header().Set("X-She11-Job", jobID)

	progress := func(done, total int64) {
		w.jobs.update(jobID, func(j *webUIJob) { j.Done, j.Total = done, total })
	}
	res, err := c.transferDownload(servers, clientID, remote, "", opts, filetransfer.ProgressFunc(progress))
	if err != nil {
		status := "failed"
		if errors.Is(err, ErrCancelled) || ctx.Err() != nil {
			status = "cancelled"
		}
		w.jobs.update(jobID, func(j *webUIJob) { j.Status, j.Error = status, err.Error() })
		if stream.n == 0 {
			rw.Header().Del("Content-Disposition")
			rw.Header().Del("Content-Type")
			writeAPIError(rw, http.StatusBadRequest, err)
		}
		return
	}
	w.jobs.update(jobID, func(j *webUIJob) {
		j.Status, j.Done, j.SHA256 = "done", res.Bytes, res.SHA256
	})
}

func (w *WebUI) handleFileUpload(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, 4<<30)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	clientID := r.FormValue("client_id")
	remote := r.FormValue("remote_path")
	if clientID == "" || remote == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client_id and remote_path are required"))
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	defer f.Close()
	tmp, err := os.CreateTemp("", "she11-webui-up-*")
	if err != nil {
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	local := tmp.Name()
	defer os.Remove(local)
	if _, err := io.Copy(tmp, f); err != nil {
		_ = tmp.Close()
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	if err := tmp.Close(); err != nil {
		writeAPIError(rw, http.StatusInternalServerError, err)
		return
	}
	if hdr.Size > 0 {
		_ = hdr.Size
	}

	jobID := w.jobs.create()
	_, c, servers, _ := w.fileCtx(r)
	q := map[string]string{
		"compress":  r.FormValue("compress"),
		"overwrite": r.FormValue("overwrite"),
	}
	opts := w.transferOptions(r, q)
	opts.Context = r.Context()
	opts.Preserve = false
	res, err := c.transferUpload(servers, clientID, local, remote, opts,
		func(done, total int64) {
			w.jobs.update(jobID, func(j *webUIJob) { j.Done, j.Total = done, total })
		})
	if err != nil {
		w.jobs.update(jobID, func(j *webUIJob) { j.Status, j.Error = "failed", err.Error() })
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	w.jobs.update(jobID, func(j *webUIJob) {
		j.Status, j.Done, j.SHA256 = "done", res.Bytes, res.SHA256
	})
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "result": res, "job": jobID})
}

// handleFileRoots lists the client's filesystem entry points (drive letters
// on Windows) for the WebUI's "This PC" view.
func (w *WebUI) handleFileRoots(rw http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client_id")
	if clientID == "" {
		writeAPIError(rw, http.StatusBadRequest, fmt.Errorf("client_id is required"))
		return
	}
	_, c, servers, kind := w.fileCtx(r)
	_, data, err := c.inspectFile(servers, clientID, proto.ModeFileRoots, "",
		InspectOptions{ProtoKind: kind, Context: r.Context()})
	if err != nil {
		writeAPIError(rw, http.StatusBadRequest, err)
		return
	}
	var payload interface{}
	if err := json.Unmarshal(data, &payload); err != nil {
		payload = map[string]interface{}{"raw": string(data)}
	}
	writeJSON(rw, http.StatusOK, map[string]interface{}{"ok": true, "result": payload})
}
