package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"sync"
)

// stdioFrames sits between stdin and the MCP SDK. It passes on each line
// that is a JSON object or array, and answers any other line itself with a
// JSON-RPC error (id null), so one bad line does not end the session.
// Every write to stdout, the SDK's and its own, goes out as whole lines.
type stdioFrames struct {
	mu  sync.Mutex
	out io.Writer
}

// lineWriter collects one writer's bytes and writes each complete line
// under the shared lock, so two writers never interleave inside a line.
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
	w.f.mu.Lock()
	_, err := w.f.out.Write(w.buf[:i+1])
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
// lines and answering lines that cannot be a JSON-RPC message.
func (f *stdioFrames) reader(in io.Reader) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		br := bufio.NewReader(in)
		for {
			line, err := br.ReadBytes('\n')
			if t := bytes.TrimSpace(line); len(t) > 0 {
				if code, msg, id := frameError(t); code != 0 {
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

// frameError is the JSON-RPC error a line gets instead of being read, with
// the id to answer under, or code 0 for a line to pass on.
func frameError(line []byte) (int, string, json.RawMessage) {
	if !json.Valid(line) {
		return -32700, "Parse error: the line is not valid JSON", nil
	}
	if line[0] == '[' {
		var batch []json.RawMessage
		if json.Unmarshal(line, &batch) != nil || len(batch) == 0 {
			return -32600, "Invalid Request: an empty or malformed batch", nil
		}
		for _, m := range batch {
			if code, msg, _ := frameError(bytes.TrimSpace(m)); code != 0 {
				return code, msg, nil
			}
		}
		return 0, "", nil
	}
	var m struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if line[0] != '{' || json.Unmarshal(line, &m) != nil {
		return -32600, "Invalid Request: a message is a JSON object", nil
	}
	id := m.ID
	if len(id) == 0 || (id[0] != '"' && (id[0] < '0' || id[0] > '9') && id[0] != '-') {
		id = nil
	}
	if m.JSONRPC != "2.0" {
		return -32600, `Invalid Request: "jsonrpc" must be "2.0"`, id
	}
	if m.Method == "" && m.Result == nil && m.Error == nil {
		return -32600, `Invalid Request: a message needs "method", "result" or "error"`, id
	}
	return 0, "", nil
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
