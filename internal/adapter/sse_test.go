package adapter

import (
	"errors"
	"strings"
	"testing"
)

func readAllFrames(t *testing.T, input string, limit int) ([]sseFrame, error) {
	t.Helper()
	decoder := newSSEDecoderLimit(strings.NewReader(input), limit)
	var frames []sseFrame
	for {
		event, data, ok, err := decoder.Next()
		if err != nil {
			return frames, err
		}
		if !ok {
			return frames, nil
		}
		frames = append(frames, sseFrame{event: event, data: data})
	}
}

func TestSSEDecoderReadsEvents(t *testing.T) {
	frames, err := readAllFrames(t, ""+
		"event: delta\n"+
		"data: one\n"+
		"data: two\n"+
		"\n"+
		": keepalive\n"+
		"\n"+
		"data: three\n"+
		"\n"+
		"data: [DONE]\n"+
		"\n", 0)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(frames) != 2 {
		t.Fatalf("frames = %d, want 2: %+v", len(frames), frames)
	}
	if frames[0].event != "delta" || frames[0].data != "one\ntwo" {
		t.Fatalf("first frame = %+v", frames[0])
	}
	// A data line without an event name is the default "message" event.
	if frames[1].event != "message" || frames[1].data != "three" {
		t.Fatalf("second frame = %+v", frames[1])
	}
}

func TestSSEDecoderDeliversAnUnterminatedFrame(t *testing.T) {
	frames, err := readAllFrames(t, "data: tail", 0)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(frames) != 1 || frames[0].data != "tail" {
		t.Fatalf("frames = %+v", frames)
	}
}

func TestSSEDecoderAcceptsCRLFLineEndings(t *testing.T) {
	frames, err := readAllFrames(t, "event: delta\r\ndata: one\r\n\r\n", 0)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(frames) != 1 || frames[0].event != "delta" || frames[0].data != "one" {
		t.Fatalf("frames = %+v", frames)
	}
}

func TestSSEDecoderIgnoresEmptyInput(t *testing.T) {
	frames, err := readAllFrames(t, "", 0)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(frames) != 0 {
		t.Fatalf("frames = %+v, want none", frames)
	}
}

func TestSSEDecoderIgnoresUnknownFields(t *testing.T) {
	frames, err := readAllFrames(t, "id: 7\nretry: 100\ndata: payload\n\n", 0)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(frames) != 1 || frames[0].data != "payload" {
		t.Fatalf("frames = %+v", frames)
	}
}

func TestSSEDecoderEnforcesTheStreamLimit(t *testing.T) {
	_, err := readAllFrames(t, "data: abcdef\n\n", 8)
	if !errors.Is(err, errStreamTooLarge) {
		t.Fatalf("err = %v, want errStreamTooLarge", err)
	}
}

// A generic SSE stream — the model and agent connectors — must keep the same
// budget as its non-streaming path, and must not inherit the wider MCP frame
// budget (evaluation v14-N2).
func TestStreamDefaultLimitMatchesNonStreamBudget(t *testing.T) {
	if streamDefaultLimit != DefaultModelMaxBytes {
		t.Fatalf("streamDefaultLimit = %d, DefaultModelMaxBytes = %d", streamDefaultLimit, DefaultModelMaxBytes)
	}
	if streamDefaultLimit == mcpFrameLimit {
		t.Fatalf("streamDefaultLimit must not equal mcpFrameLimit (%d)", mcpFrameLimit)
	}
}

// The MCP SSE arm keeps the shared 2 MiB frame budget: choosing
// text/event-stream cannot widen or narrow the answer relative to JSON
// (evaluation v12-N1, v14-N1).
func TestMCPSSEArmUsesTheFrameLimit(t *testing.T) {
	// A frame just under mcpFrameLimit is accepted.
	under := strings.Repeat("x", mcpFrameLimit-64)
	dec := newSSEDecoderLimit(strings.NewReader("data: "+under+"\n\n"), mcpFrameLimit)
	if _, _, ok, err := dec.Next(); err != nil || !ok {
		t.Fatalf("under-budget frame: ok = %v, err = %v", ok, err)
	}
	// A stream over the same budget is refused.
	over := strings.Repeat("data: "+strings.Repeat("y", 30<<10)+"\n\n", 72)
	dec = newSSEDecoderLimit(strings.NewReader(over), mcpFrameLimit)
	for {
		_, _, ok, err := dec.Next()
		if err != nil {
			if !errors.Is(err, errStreamTooLarge) {
				t.Fatalf("err = %v, want errStreamTooLarge", err)
			}
			return
		}
		if !ok {
			t.Fatal("the MCP frame budget never tripped")
		}
	}
}

func TestSSEDecoderAcceptsOneLongLineWithinBudget(t *testing.T) {
	payload := strings.Repeat("x", 100<<10)
	frames, err := readAllFrames(t, "data: "+payload+"\n\n", mcpFrameLimit)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(frames) != 1 || frames[0].data != payload {
		t.Fatalf("frames = %d, data length = %d", len(frames), len(frames[0].data))
	}
}

func TestSSEDecoderRejectsASingleLinePastTheBudget(t *testing.T) {
	line := "data: " + strings.Repeat("x", mcpFrameLimit) + "\n\n"
	_, err := readAllFrames(t, line, mcpFrameLimit)
	if !errors.Is(err, errStreamTooLarge) {
		t.Fatalf("err = %v, want errStreamTooLarge", err)
	}
}

func TestSSEDecoderStopsAtDoneWithoutReadingFurther(t *testing.T) {
	frames, err := readAllFrames(t, "data: [DONE]\n\ndata: after\n\n", 0)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(frames) != 0 {
		t.Fatalf("frames = %+v, want none after [DONE]", frames)
	}
}
