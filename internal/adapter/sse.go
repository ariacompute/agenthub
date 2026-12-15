package adapter

import (
	"bufio"
	"errors"
	"io"
	"strings"

	"agenthub/internal/netutil"
)

// errStreamTooLarge separates "the upstream streamed more than we were willing
// to read" from a malformed frame: the first is a resource limit, the second a
// protocol violation. Callers map both to a machine readable adapter code.
var errStreamTooLarge = errors.New("adapter: streamed response exceeds the limit")

const (
	// sseMaxLineBytes caps one line. It is aligned with the MCP frame budget so
	// a single large `data:` line cannot make the event-stream arm diverge from
	// the JSON arm before the shared budget is reached (evaluation v14-N1). The
	// stream total below remains the real bound on a gateway that never emits a
	// newline.
	sseMaxLineBytes = mcpFrameLimit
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
type sseDecoder struct {
	sc    *bufio.Scanner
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
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), sseMaxLineBytes)
	return &sseDecoder{sc: sc, limit: limit}
}

// Next returns one event. ok is false when the stream ended, either because the
// upstream sent [DONE] or because it closed cleanly. An incomplete frame at EOF
// is still delivered: some servers omit the trailing blank line.
func (d *sseDecoder) Next() (event, data string, ok bool, err error) {
	for d.sc.Scan() {
		line := d.sc.Text()
		d.total += len(line) + 1
		if d.total > d.limit {
			return "", "", false, errStreamTooLarge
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
	if err := d.sc.Err(); err != nil {
		// A SafeClient body limit tripping before the decoder's own budget is
		// the same failure: a stream that exceeded its allowance
		// (evaluation v14-N3).
		if netutil.IsBodyTooLarge(err) {
			return "", "", false, errStreamTooLarge
		}
		return "", "", false, err
	}
	frame, hasData := d.flush()
	if !hasData {
		return "", "", false, nil
	}
	return frame.event, frame.data, true, nil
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
