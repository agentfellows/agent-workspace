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
//
// An agent may hang up before the provider has counted even the input. Close
// then reads on until it has. When that fails too, guess is what is charged.
type meter struct {
	rc       io.ReadCloser
	sse      bool
	guess    Usage
	gotCount func() // called when the provider's count is in, maybe many times
	done     func(model string, u Usage, estimated bool)

	openAI    bool   // the answer is in OpenAI's format
	answering bool   // OpenAI's stream: some of the answer has come
	failure   string // why the call failed after an answer had begun, in the provider's words

	counted bool // SSE: the input's count is in. JSON: the whole reply is

	pending   []byte       // SSE: bytes of an incomplete line
	uncounted int64        // SSE: bytes of output since the provider's last count
	body      bytes.Buffer // JSON: buffered response
	size      int64        // JSON: bytes passed on, buffered or not
	model     string
	usage     Usage
	tools     []toolUse       // in the answer, and not told to gotTools yet
	gotTools  func([]toolUse) // nil when nobody wants to know
	once      sync.Once
}

func newMeter(rc io.ReadCloser, sse bool, guess Usage, gotCount func(), done func(string, Usage, bool)) *meter {
	return &meter{rc: rc, sse: sse, guess: guess, gotCount: gotCount, done: done}
}

func (m *meter) Read(p []byte) (int, error) {
	n, err := m.rc.Read(p)
	if n > 0 {
		m.observe(p[:n])
	}
	if err == io.EOF {
		// A stream of OpenAI's that ends without its last event has no count.
		m.counted = m.counted || !m.openAI || !m.sse
		m.finish()
	}
	if m.counted {
		m.gotCount()
	}
	return n, err
}

func (m *meter) Close() error {
	// The gateway ends the call when this takes too long (see stayOn), and
	// the read then fails.
	buf := make([]byte, 4096)
	for !m.counted {
		if _, err := m.Read(buf); err != nil {
			break
		}
	}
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
	Usage *Usage    `json:"usage"`
	Block *toolUse  `json:"content_block"`
	Error *apiError `json:"error"`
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
	if m.openAI {
		m.openAILine(bytes.TrimSpace(data))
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
			m.counted = true
		}
	case "error":
		m.counted = true // the call failed, and no count will come
		m.fails(ev.Error)
	case "content_block_start":
		if ev.Block != nil {
			m.sawBlock(*ev.Block)
		}
	case "content_block_delta":
		m.uncounted += int64(len(ev.Delta.Text) + len(ev.Delta.PartialJSON) + len(ev.Delta.Thinking))
	case "message_delta":
		// The answer is over. The agent has not been passed this yet, so it
		// cannot come back with a result before the call is known.
		m.tellTools()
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

// apiError is a failure inside an answer, which has status 200.
type apiError struct {
	Message string `json:"message"`
}

// fails notes why the call failed. The first reason stays: OpenAI's stream
// gives it twice.
func (m *meter) fails(e *apiError) {
	if m.failure != "" {
		return
	}
	m.failure = "the provider ended its answer with an error"
	if e != nil && e.Message != "" {
		m.failure = shorten300(e.Message)
	}
}

func (m *meter) sawBlock(b toolUse) {
	if b.Type == "tool_use" && m.gotTools != nil {
		m.tools = append(m.tools, b)
	}
}

func (m *meter) tellTools() {
	if len(m.tools) > 0 {
		m.gotTools(m.tools)
		m.tools = nil
	}
}

func (m *meter) finish() {
	m.once.Do(func() {
		defer m.tellTools()
		uncounted := m.uncounted
		if !m.counted || m.openAI && !m.sse && !m.openAIBody() {
			m.done(m.model, m.guess, true)
			return
		}
		if !m.sse && !m.openAI {
			var msg struct {
				Model   string    `json:"model"`
				Usage   Usage     `json:"usage"`
				Content []toolUse `json:"content"`
			}
			if json.Unmarshal(m.body.Bytes(), &msg) == nil {
				m.model, m.usage = msg.Model, msg.Usage
				for _, b := range msg.Content {
					m.sawBlock(b)
				}
			} else {
				uncounted = m.size // not JSON, or too long to buffer
			}
		}
		m.usage.OutputTokens += (uncounted + bytesPerToken - 1) / bytesPerToken
		m.done(m.model, m.usage, uncounted > 0)
	})
}

const (
	// unsaidAnswer is the longest answer assumed of a call that named no
	// limit: as long as any model's we know of.
	unsaidAnswer = 128_000
	// maxAnswer keeps a limit made up by the agent from overflowing a sum. No
	// model answers at such length, so it is still a guess on the high side.
	maxAnswer = 10_000_000
)

// longestAnswer is the most a call may have been answered with, in tokens.
func longestAnswer(maxTokens int64) int64 {
	if maxTokens <= 0 {
		return unsaidAnswer
	}
	return min(maxTokens, maxAnswer)
}

// guessUsage is what a call that nobody counted is taken to have used. It is
// meant to be too high: all of the input is the dearest kind there is, a long
// cache write.
func guessUsage(requestBytes, answer int64) Usage {
	in := (requestBytes + bytesPerToken - 1) / bytesPerToken
	return Usage{CacheCreationInputTokens: in, CacheCreation: &CacheCreation{Ephemeral1h: in}, OutputTokens: answer}
}
