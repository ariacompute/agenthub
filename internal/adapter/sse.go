package adapter

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

// errStreamTooLarge separates "the upstream streamed more than we were willing
// to read" from a malformed frame: the first is a resource limit, the second a
// protocol violation. Callers map both to a machine readable adapter code.
var errStreamTooLarge = errors.New("adapter: streamed response exceeds the limit")

const (
	// sseReadBufferBytes is the fixed read buffer per connection. Lines longer
	// than it are accumulated in fragments up to the decoder's total budget, so
	// the buffer does not grow with the largest legal line.
	sseReadBufferBytes = 4 << 10
	// streamDefaultLimit caps a generic SSE stream — the model and agent
	// connectors. It matches DefaultModelMaxBytes so their streaming and
	// non-streaming requests share one budget; the wider MCP frame budget is a
	// separate constant and does not leak into these connectors
	// (evaluation v14-N2).
	streamDefaultLimit = DefaultModelMaxBytes
)

// sseDecoder reads Server-Sent Events the way every OpenAI compatible gateway
// and A2A streaming endpoint writes them: "event:" and "data:" fields, blank
// line separated, comments (":") as heartbeats, "[DONE]" as the terminal
// sentinel. It is shared by the model and agent connectors so the two never
// drift apart.
//
// The decoder owns its byte budget: it reads one byte past the limit so an
// oversized stream is reported as errStreamTooLarge by this layer rather than
// waiting for a transport-level body cap.
type sseDecoder struct {
	r     *bufio.Reader
	limit int
	total int
	event string
	data  []string
}

func newSSEDecoder(r io.Reader) *sseDecoder {
	return newSSEDecoderLimit(r, streamDefaultLimit)
}

func newSSEDecoderLimit(r io.Reader, limit int) *sseDecoder {
	if limit <= 0 {
		limit = streamDefaultLimit
	}
	return &sseDecoder{
		r:     bufio.NewReaderSize(io.LimitReader(r, int64(limit)+1), sseReadBufferBytes),
		limit: limit,
	}
}

// Next returns one event. ok is false when the stream ended, either because the
// upstream sent [DONE] or because it closed cleanly. An incomplete frame at EOF
// is still delivered: some servers omit the trailing blank line.
func (d *sseDecoder) Next() (event, data string, ok bool, err error) {
	for {
		line, err := d.readLine()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return "", "", false, err
			}
			frame, hasData := d.flush()
			if !hasData {
				return "", "", false, nil
			}
			return frame.event, frame.data, true, nil
		}
		if line == "" {
			frame, hasData := d.flush()
			if !hasData {
				continue
			}
			return frame.event, frame.data, true, nil
		}
		if strings.HasPrefix(line, ":") {
			// Comment or keep-alive; it carries no payload.
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			d.event = value
		case "data":
			if strings.TrimSpace(value) == "[DONE]" {
				return "", "", false, nil
			}
			d.data = append(d.data, value)
		}
	}
}

// readLine reads one line without a fixed token ceiling. Fragments are
// accumulated only while a single line spans the fixed read buffer; every raw
// byte, including line endings, counts toward the stream budget.
func (d *sseDecoder) readLine() (string, error) {
	var line []byte
	for {
		frag, err := d.r.ReadSlice('\n')
		d.total += len(frag)
		if d.total > d.limit {
			return "", errStreamTooLarge
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			line = append(line, frag...)
			continue
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return "", err
			}
			if len(line) == 0 && len(frag) == 0 {
				return "", io.EOF
			}
			line = append(line, frag...)
			return trimSSELine(line), nil
		}
		line = append(line, frag...)
		return trimSSELine(line), nil
	}
}

func trimSSELine(line []byte) string {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	return string(line)
}

type sseFrame struct {
	event string
	data  string
}

func (d *sseDecoder) flush() (sseFrame, bool) {
	if len(d.data) == 0 && d.event == "" {
		return sseFrame{}, false
	}
	event := d.event
	if event == "" {
		event = "message"
	}
	frame := sseFrame{event: event, data: strings.Join(d.data, "\n")}
	d.event, d.data = "", nil
	return frame, true
}
