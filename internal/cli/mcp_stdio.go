package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

// maxStdioLine is the longest stdio line read as a message; a longer one is
// answered with a parse error and skipped, never held whole.
const maxStdioLine = 4 << 20

// stdioFrames sits between stdin and the MCP SDK. It passes on each line
// that is a JSON-RPC message the SDK can take, and answers any other line
// itself with a JSON-RPC error, so one bad line does not end the session:
// a line that is not JSON or is too long, an id of the wrong type, an id
// already used by a request in flight, and a second initialize. Every
// write to stdout, the SDK's and its own, goes out as whole lines.
type stdioFrames struct {
	mu       sync.Mutex
	out      io.Writer
	inFlight map[string]bool // ids of requests not answered yet
	inited   bool            // an initialize was passed on
}

// lineWriter collects the SDK's bytes and writes each complete line under
// the shared lock, so two writers never interleave inside a line. It
// notes the ids the SDK answers.
type lineWriter struct {
	f   *stdioFrames
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	i := bytes.LastIndexByte(w.buf, '\n')
	if i < 0 {
		return len(p), nil
	}
	lines := w.buf[:i+1]
	w.f.mu.Lock()
	for _, l := range bytes.Split(bytes.TrimSpace(lines), []byte("\n")) {
		for _, id := range answeredIDs(l) {
			delete(w.f.inFlight, id)
		}
	}
	_, err := w.f.out.Write(lines)
	w.f.mu.Unlock()
	w.buf = append(w.buf[:0], w.buf[i+1:]...)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *lineWriter) Close() error { return nil }

// writer is what the SDK writes its frames to.
func (f *stdioFrames) writer() io.WriteCloser { return &lineWriter{f: f} }

// reader copies in to the returned reader line by line, dropping blank
// lines and answering lines the SDK must not see.
func (f *stdioFrames) reader(in io.Reader) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		br := bufio.NewReaderSize(in, 64<<10)
		for {
			line, tooLong, err := readLine(br, maxStdioLine)
			switch t := bytes.TrimSpace(line); {
			case tooLong:
				f.reply(-32700, "Parse error: the line is longer than 4 MiB", nil)
			case len(t) > 0:
				if code, msg, id := f.admit(t); code != 0 {
					f.reply(code, msg, id)
				} else if _, werr := pw.Write(append(t, '\n')); werr != nil {
					return
				}
			}
			if err != nil {
				if err == io.EOF {
					err = nil
				}
				pw.CloseWithError(err)
				return
			}
		}
	}()
	return pr
}

// readLine reads one line, without its end. A line longer than limit is
// read to its end and dropped, and tooLong is set.
func readLine(br *bufio.Reader, limit int) (line []byte, tooLong bool, err error) {
	for {
		chunk, err := br.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(chunk) > limit {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, tooLong, err
	}
}

// rpcMessage is the part of a JSON-RPC message the frames look at.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  *string         `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

// admit checks a line and notes the requests it holds; it returns the
// JSON-RPC error the line gets instead of being read, with the id to
// answer under, or code 0 for a line to pass on.
func (f *stdioFrames) admit(line []byte) (int, string, json.RawMessage) {
	if !json.Valid(line) {
		return -32700, "Parse error: the line is not valid JSON", nil
	}
	var msgs []rpcMessage
	if line[0] == '[' {
		var batch []json.RawMessage
		if json.Unmarshal(line, &batch) != nil || len(batch) == 0 {
			return -32600, "Invalid Request: an empty or malformed batch", nil
		}
		for _, raw := range batch {
			m, code, msg, id := parseMessage(bytes.TrimSpace(raw))
			if code != 0 {
				return code, msg, id
			}
			msgs = append(msgs, m)
		}
	} else {
		m, code, msg, id := parseMessage(line)
		if code != 0 {
			return code, msg, id
		}
		msgs = []rpcMessage{m}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inFlight == nil {
		f.inFlight = map[string]bool{}
	}
	seen := map[string]bool{}
	for _, m := range msgs {
		if m.Method == nil || len(m.ID) == 0 || string(m.ID) == "null" {
			continue
		}
		id := string(m.ID)
		if f.inFlight[id] || seen[id] {
			return -32600, "Invalid Request: id " + id + " is already used by a request that has not been answered", m.ID
		}
		if *m.Method == "initialize" && f.inited {
			return -32600, "Invalid Request: the session is already initialized", m.ID
		}
		seen[id] = true
	}
	for _, m := range msgs {
		if m.Method != nil && len(m.ID) > 0 && string(m.ID) != "null" {
			f.inFlight[string(m.ID)] = true
			if *m.Method == "initialize" {
				f.inited = true
			}
		}
	}
	return 0, "", nil
}

// parseMessage reads one message, or says why it cannot be one.
func parseMessage(line []byte) (rpcMessage, int, string, json.RawMessage) {
	var m rpcMessage
	if len(line) == 0 || line[0] != '{' || json.Unmarshal(line, &m) != nil {
		return m, -32600, "Invalid Request: a message is a JSON object", nil
	}
	if len(m.ID) > 0 && !validID(m.ID) {
		return m, -32600, "Invalid Request: an id is a string, a number or null", nil
	}
	id := m.ID
	if string(id) == "null" {
		id = nil
	}
	if m.JSONRPC != "2.0" {
		return m, -32600, `Invalid Request: "jsonrpc" must be "2.0"`, id
	}
	if m.Method == nil && m.Result == nil && m.Error == nil {
		return m, -32600, `Invalid Request: a message needs "method", "result" or "error"`, id
	}
	return m, 0, "", nil
}

// validID reports whether id is a string, a number or null.
func validID(id json.RawMessage) bool {
	switch c := id[0]; {
	case c == '"', c == '-', c >= '0' && c <= '9':
		return true
	}
	return string(id) == "null"
}

// answeredIDs are the ids of the responses in one outgoing line.
func answeredIDs(line []byte) []string {
	var msgs []rpcMessage
	if len(line) > 0 && line[0] == '[' {
		_ = json.Unmarshal(line, &msgs)
	} else {
		var m rpcMessage
		if json.Unmarshal(line, &m) == nil {
			msgs = []rpcMessage{m}
		}
	}
	var ids []string
	for _, m := range msgs {
		if m.Method == nil && len(m.ID) > 0 {
			ids = append(ids, string(m.ID))
		}
	}
	return ids
}

func (f *stdioFrames) reply(code int, msg string, id json.RawMessage) {
	var anyID any
	if id != nil {
		anyID = id
	}
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      anyID,
		"error":   map[string]any{"code": code, "message": msg},
	})
	f.mu.Lock()
	f.out.Write(append(b, '\n'))
	f.mu.Unlock()
}
