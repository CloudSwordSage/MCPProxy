package protocol

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxSSELineSize bounds a single SSE line read from an upstream response.
const MaxSSELineSize = 16 << 20

// ErrSSELineTooLong is returned when an SSE line exceeds MaxSSELineSize.
var ErrSSELineTooLong = errors.New("SSE line exceeds maximum size")

// SSEEvent is one dispatched Server-Sent Event.
type SSEEvent struct {
	Event string
	Data  string
	ID    string
}

// SSEReader incrementally parses an SSE stream.
type SSEReader struct {
	reader  *bufio.Reader
	maxLine int
	lastID  string
}

// NewSSEReader wraps r. maxLine <= 0 selects MaxSSELineSize.
func NewSSEReader(r io.Reader, maxLine int) *SSEReader {
	if maxLine <= 0 {
		maxLine = MaxSSELineSize
	}
	return &SSEReader{reader: bufio.NewReaderSize(r, 4096), maxLine: maxLine}
}

// Next returns the next event containing data, or io.EOF at stream end.
func (r *SSEReader) Next() (*SSEEvent, error) {
	eventName := ""
	var data strings.Builder
	hasData := false
	for {
		line, err := r.readLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			return nil, err
		}
		if line == "" {
			if hasData {
				return &SSEEvent{Event: eventName, Data: data.String(), ID: r.lastID}, nil
			}
			eventName = ""
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if found {
			value = strings.TrimPrefix(value, " ")
		}
		switch field {
		case "data":
			if hasData {
				data.WriteByte('\n')
			}
			data.WriteString(value)
			hasData = true
		case "event":
			eventName = value
		case "id":
			if !strings.ContainsRune(value, 0) {
				r.lastID = value
			}
		}
	}
}

func (r *SSEReader) readLine() (string, error) {
	var buf []byte
	for {
		fragment, err := r.reader.ReadSlice('\n')
		if len(buf)+len(fragment) > r.maxLine {
			return "", ErrSSELineTooLong
		}
		buf = append(buf, fragment...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) == 0 {
				return "", io.EOF
			}
			if errors.Is(err, io.EOF) {
				return "", io.EOF
			}
			return "", err
		}
		return strings.TrimRight(string(buf), "\r\n"), nil
	}
}

// WriteSSEEvent writes one SSE event with the default "message" event name.
func WriteSSEEvent(w io.Writer, event string, data []byte) error {
	if event == "" {
		event = "message"
	}
	if _, err := fmt.Fprintf(w, "event: %s\n", event); err != nil {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if _, err := fmt.Fprintf(w, "data: %s\n", line); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "\n")
	return err
}
