package commander

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"she11/src/shared/proto"
	"she11/src/shared/transport"
)

type webUISession struct {
	id        string
	clientID  string
	lc        *liveConn
	stm       transport.Stream
	sid       string
	writeMu   sync.Mutex
	closeOnce sync.Once
}

func (s *webUISession) send(conn *websocket.Conn, ctx context.Context, mt websocket.MessageType, b []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return conn.Write(ctx, mt, b)
}

func (s *webUISession) close() {
	s.closeOnce.Do(func() {
		stop := boundControl(s.lc, 2*time.Second)
		_ = s.lc.ctl.Send(proto.TClose, proto.CloseMsg{SessionID: s.sid})
		stop()
		_ = s.stm.Close()
		_ = s.lc.conn.CloseWithError(0, "webui session closed")
	})
}

type webUISessions struct {
	mu  sync.Mutex
	m   map[string]*webUISession
	seq uint64
}

func newWebUISessions() *webUISessions { return &webUISessions{m: map[string]*webUISession{}} }

func (ss *webUISessions) add(s *webUISession) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.seq++
	s.id = fmt.Sprintf("w%d", ss.seq)
	ss.m[s.id] = s
}

func (ss *webUISessions) remove(id string) {
	ss.mu.Lock()
	delete(ss.m, id)
	ss.mu.Unlock()
}

func (ss *webUISessions) CloseAll() {
	ss.mu.Lock()
	sessions := make([]*webUISession, 0, len(ss.m))
	for _, s := range ss.m {
		sessions = append(sessions, s)
	}
	ss.m = map[string]*webUISession{}
	ss.mu.Unlock()
	for _, s := range sessions {
		s.close()
	}
}

func (w *WebUI) handleTerminal(rw http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(rw, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"127.0.0.1:*", "localhost:*", "::1:*"},
	})
	if err != nil {
		return
	}
	defer conn.CloseNow()

	q := r.URL.Query()
	clientID := q.Get("client_id")
	if clientID == "" {
		_ = conn.Close(websocket.StatusPolicyViolation, "client_id required")
		return
	}
	shell := q.Get("shell")
	if shell == "" {
		shell = w.store.Snapshot().General.ShellType
	}
	if shell == "" {
		shell = "default"
	}
	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	if cols < 20 || cols > 500 {
		cols = 120
	}
	if rows < 5 || rows > 200 {
		rows = 36
	}

	c := w.commanderForCall()
	servers := w.store.EnabledServers()
	lc, realID, err := c.pickTarget(servers, clientID, w.transportKind())
	if err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, err.Error())
		return
	}
	// The browser's xterm.js is a real terminal: it answers DA, CPR and
	// OSC 10/11 itself, with the actual theme colours and cursor position.
	// Tell the agent this session has a human terminal ("cli") so it does not
	// inject fake answers on top of xterm.js's own ones. Older agents already
	// understand "cli"; a "webui" operator would make them synthesize replies
	// with #1f1f1f/#f0f0f0 colours and a bogus 1;1 cursor report, which rich
	// TUIs use for layout and colour detection (broken box lines, half emoji).
	// It also makes the agent forward COLORTERM=truecolor from this Open.
	o := proto.Open{
		ClientID: realID, Shell: shell, Mode: proto.ModePTY,
		Term: "xterm-256color", ColorTerm: "truecolor",
		Cols: cols, Rows: rows, Operator: "cli",
	}
	stm, sid, err := c.openSession(lc, o)
	if err != nil {
		_ = lc.conn.CloseWithError(0, "open failed")
		_ = conn.Close(websocket.StatusInternalError, err.Error())
		return
	}
	sess := &webUISession{clientID: realID, lc: lc, stm: stm, sid: sid}
	w.sessions.add(sess)
	defer func() {
		w.sessions.remove(sess.id)
		sess.close()
	}()

	ctx := r.Context()
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 8192)
		for {
			n, err := stm.Read(buf)
			if n > 0 {
				if we := sess.send(conn, ctx, websocket.MessageBinary, buf[:n]); we != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		for {
			env, err := lc.ctl.Recv()
			if err != nil {
				return
			}
			if env.Type != proto.TExit {
				continue
			}
			m, _ := proto.Decode[proto.ExitMsg](env)
			b, _ := json.Marshal(map[string]interface{}{"type": "exit", "code": m.Code})
			_ = sess.send(conn, ctx, websocket.MessageText, b)
			return
		}
	}()

	for {
		mt, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		switch mt {
		case websocket.MessageBinary:
			if len(data) > 0 {
				if _, err := stm.Write(data); err != nil {
					return
				}
			}
		case websocket.MessageText:
			var ctl struct {
				Type string `json:"type"`
				Cols int    `json:"cols"`
				Rows int    `json:"rows"`
			}
			if err := json.Unmarshal(data, &ctl); err != nil {
				continue
			}
			switch ctl.Type {
			case "resize":
				if ctl.Cols < 1 || ctl.Rows < 1 || ctl.Cols > 500 || ctl.Rows > 200 {
					continue
				}
				stop := boundControl(lc, c.timeout)
				_ = lc.ctl.Send(proto.TResize, proto.Resize{SessionID: sid, Cols: ctl.Cols, Rows: ctl.Rows})
				stop()
			case "close":
				return
			}
		}
	}
}
