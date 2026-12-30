package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxMessage bounds one message. The arguments of the tools are short.
const maxMessage = 1 << 20

const callTimeout = time.Minute

// ServeHTTP implements the Streamable HTTP transport. It always answers with
// one JSON object, as no tool runs long enough for a stream.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessage))
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write(failure(nil, codeInvalidRequest, "the message is too large"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	answer, status := s.Handle(ctx, body, r.Header)
	if answer != nil {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	_, _ = w.Write(answer)
}

// Handler answers one message, with nil for a notification.
type Handler func(ctx context.Context, message []byte) []byte

// Local answers messages from the store of s.
func (s *Server) Local(ctx context.Context, message []byte) []byte {
	answer, _ := s.Handle(ctx, message, nil)
	return answer
}

// ServeLines implements the stdio transport: one message on each line. It
// returns when in ends.
func ServeLines(ctx context.Context, in io.Reader, out io.Writer, handle Handler) error {
	r := bufio.NewReaderSize(in, 64<<10)
	for ctx.Err() == nil {
		line, tooLong, err := readLine(r)
		if tooLong {
			if _, err := fmt.Fprintf(out, "%s\n", failure(nil, codeInvalidRequest, "the message is too large")); err != nil {
				return err
			}
		} else if line = bytes.TrimSpace(line); len(line) > 0 {
			c, cancel := context.WithTimeout(ctx, callTimeout)
			answer := handle(c, line)
			cancel()
			if answer != nil {
				if _, err := out.Write(append(answer, '\n')); err != nil {
					return err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func readLine(r *bufio.Reader) (line []byte, tooLong bool, err error) {
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > maxMessage {
			line, tooLong = nil, true
		}
		if !tooLong {
			line = append(line, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, tooLong, err
		}
	}
}

func failure(id json.RawMessage, code int, msg string) []byte {
	return encode(response{Version: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}})
}

// Proxy passes messages on to the server at url, for clients that can only
// start a program.
func Proxy(client *http.Client, url, token, userAgent string) Handler {
	return func(ctx context.Context, message []byte) []byte {
		var req request
		var p params
		_ = json.Unmarshal(message, &req)
		_ = json.Unmarshal(req.Params, &p)
		answer, err := forward(ctx, client, url, token, userAgent, message, req.Method, p)
		if len(req.ID) == 0 && json.Valid(message) {
			return nil
		}
		if err != nil {
			return failure(req.ID, codeInternal, err.Error())
		}
		return answer
	}
}

func forward(ctx context.Context, client *http.Client, url, token, userAgent string, message []byte, method string, p params) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(message))
	if err != nil {
		return nil, err
	}
	h := r.Header
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json, text/event-stream")
	h.Set("User-Agent", userAgent)
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	var version string
	if json.Unmarshal(p.Meta[metaVersion], &version) == nil {
		h.Set("MCP-Protocol-Version", encodeHeader(version))
		h.Set("Mcp-Method", encodeHeader(method))
		if p.Name != "" {
			h.Set("Mcp-Name", encodeHeader(p.Name))
		}
	}
	resp, err := client.Do(r)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the flaketrap server: %w", err)
	}
	defer resp.Body.Close()
	const maxAnswer = 32 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return nil, fmt.Errorf("the answer of the flaketrap server broke off: %w", err)
	}
	var answer struct {
		Version string `json:"jsonrpc"`
		Error   any    `json:"error"`
	}
	if json.Unmarshal(body, &answer) == nil && answer.Version == "2.0" {
		var line bytes.Buffer
		if err := json.Compact(&line, body); err != nil {
			return nil, err
		}
		return line.Bytes(), nil
	}
	switch reason, _ := answer.Error.(string); {
	case resp.StatusCode == http.StatusAccepted:
		return nil, nil
	case resp.StatusCode == http.StatusNotFound:
		return nil, errors.New("the flaketrap server has no MCP endpoint; it needs version 0.0.6 or later")
	case reason != "":
		return nil, fmt.Errorf("the flaketrap server refused: %s", reason)
	}
	return nil, fmt.Errorf("the flaketrap server answered with status %d", resp.StatusCode)
}

const (
	base64Prefix = "=?base64?"
	base64Suffix = "?="
)

func encodeHeader(v string) string {
	plain := strings.TrimSpace(v) == v && !strings.HasPrefix(v, base64Prefix)
	for _, r := range v {
		plain = plain && r >= 0x20 && r < 0x7f
	}
	if plain {
		return v
	}
	return base64Prefix + base64.StdEncoding.EncodeToString([]byte(v)) + base64Suffix
}

func decodeHeader(v string) string {
	if inner, ok := strings.CutPrefix(v, base64Prefix); ok {
		if inner, ok := strings.CutSuffix(inner, base64Suffix); ok {
			if b, err := base64.StdEncoding.DecodeString(inner); err == nil {
				return string(b)
			}
		}
	}
	return v
}
