package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"
)

// Usage mirrors the Messages API usage object.
type Usage struct {
	InputTokens              int64          `json:"input_tokens"`
	CacheCreationInputTokens int64          `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64          `json:"cache_read_input_tokens"`
	OutputTokens             int64          `json:"output_tokens"`
	CacheCreation            *CacheCreation `json:"cache_creation,omitempty"`
}

// CacheCreation splits cache writes by TTL.
type CacheCreation struct {
	Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
	Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
}

// BudgetTokens is the token count charged against a session's token budget:
// uncached input, cache writes and output. Cache reads are excluded because a
// long agent session re-reads its whole context on every turn; they are still
// charged in cost. See docs/rfcs/0003-model-gateway.md.
func (u Usage) BudgetTokens() int64 {
	return u.InputTokens + u.CacheCreationInputTokens + u.OutputTokens
}

// maxBufferedJSON bounds how much of a non-streaming response is buffered for
// usage extraction.
const maxBufferedJSON = 16 << 20

// bytesPerToken turns output the provider gave no count for into tokens. Text
// is about 4 bytes a token in English and fewer in code and other languages,
// so 3 errs towards charging more: a reply cut off on purpose must not be a
// way under the budget.
const bytesPerToken = 3

// meter wraps a response body, passing bytes through untouched while
// extracting the model and usage. done is called exactly once, at EOF or
// Close, with whatever was observed. The provider counts a reply's output
// only near its end, so for one cut off before that the output is estimated
// from what was passed on, and estimated is true.
type meter struct {
	rc   io.ReadCloser
	sse  bool
	done func(model string, u Usage, estimated bool)

	pending   []byte       // SSE: bytes of an incomplete line
	uncounted int64        // SSE: bytes of output since the provider's last count
	body      bytes.Buffer // JSON: buffered response
	size      int64        // JSON: bytes passed on, buffered or not
	model     string
	usage     Usage
	once      sync.Once
}

func newMeter(rc io.ReadCloser, sse bool, done func(string, Usage, bool)) *meter {
	return &meter{rc: rc, sse: sse, done: done}
}

func (m *meter) Read(p []byte) (int, error) {
	n, err := m.rc.Read(p)
	if n > 0 {
		m.observe(p[:n])
	}
	if err == io.EOF {
		m.finish()
	}
	return n, err
}

func (m *meter) Close() error {
	m.finish()
	return m.rc.Close()
}

func (m *meter) observe(b []byte) {
	if !m.sse {
		m.size += int64(len(b))
		if m.body.Len()+len(b) <= maxBufferedJSON {
			m.body.Write(b)
		}
		return
	}
	m.pending = append(m.pending, b...)
	for {
		i := bytes.IndexByte(m.pending, '\n')
		if i < 0 {
			return
		}
		m.sseLine(bytes.TrimRight(m.pending[:i], "\r"))
		m.pending = m.pending[i+1:]
	}
}

type sseEvent struct {
	Type    string `json:"type"`
	Message *struct {
		Model string `json:"model"`
		Usage Usage  `json:"usage"`
	} `json:"message"`
	Usage *Usage `json:"usage"`
	// Delta is a piece of output: text, a tool call's arguments or thinking.
	Delta struct {
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		Thinking    string `json:"thinking"`
	} `json:"delta"`
}

func (m *meter) sseLine(line []byte) {
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	var ev sseEvent
	if json.Unmarshal(bytes.TrimSpace(data), &ev) != nil {
		return
	}
	switch ev.Type {
	case "message_start":
		if ev.Message != nil {
			m.model = ev.Message.Model
			m.usage = ev.Message.Usage
		}
	case "content_block_delta":
		m.uncounted += int64(len(ev.Delta.Text) + len(ev.Delta.PartialJSON) + len(ev.Delta.Thinking))
	case "message_delta":
		// message_delta usage is cumulative; take any non-zero field.
		if u := ev.Usage; u != nil {
			if u.OutputTokens > 0 {
				m.usage.OutputTokens = u.OutputTokens
				m.uncounted = 0 // the count covers everything before it
			}
			if u.InputTokens > 0 {
				m.usage.InputTokens = u.InputTokens
			}
			if u.CacheCreationInputTokens > 0 {
				m.usage.CacheCreationInputTokens = u.CacheCreationInputTokens
			}
			if u.CacheReadInputTokens > 0 {
				m.usage.CacheReadInputTokens = u.CacheReadInputTokens
			}
		}
	}
}

func (m *meter) finish() {
	m.once.Do(func() {
		uncounted := m.uncounted
		if !m.sse {
			var msg struct {
				Model string `json:"model"`
				Usage Usage  `json:"usage"`
			}
			if json.Unmarshal(m.body.Bytes(), &msg) == nil {
				m.model, m.usage = msg.Model, msg.Usage
			} else {
				uncounted = m.size // cut off, or too long to buffer
			}
		}
		m.usage.OutputTokens += (uncounted + bytesPerToken - 1) / bytesPerToken
		m.done(m.model, m.usage, uncounted > 0)
	})
}
