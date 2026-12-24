package agent

import (
	"strings"
	"sync"
	"time"
)

// TokenBus is an ephemeral, in-memory pub/sub for live model output. Tokens
// are not durable facts and never enter the journal (the event model forbids
// per-token events); the journal keeps turn-level model.completed /
// model.text_delta records while this bus carries the live stream to
// subscribed UI clients. It exists for the single-process kernel: with
// multi-node workers the bus needs a real transport (see docs/ROADMAP.md).
//
// Runs are sharded: a publish only ever takes the one shard mutex its runID
// hashes to, so concurrent streams do not serialize behind a single lock.
type TokenBus struct {
	shards [tokenBusShards]tokenShard
}

// tokenBusShards is the fixed shard count. Publishing a delta takes only its
// run's shard mutex, so concurrent runs streaming tokens no longer serialize
// behind one global lock (the per-delta lookup and lastSeen update were the
// hot path; fan-out itself was already non-blocking).
const tokenBusShards = 16

// tokenShard owns the run entries hashed to it. Lock order is shard.mu ->
// tokenRun.mu (sweep nests them); Publish/PublishTool/Close/Subscribe take
// only the run mutex once run() has resolved the entry under the shard lock.
type tokenShard struct {
	mu   sync.Mutex
	runs map[string]*tokenRun
}

// tokenShardIndex hashes a runID to its shard (FNV-1a, inlined so a delta
// publish does zero allocations; deterministic within the process and across
// them — the mapping must merely be stable from lookup to lookup).
func tokenShardIndex(runID string) int {
	h := uint32(2166136261)
	for i := 0; i < len(runID); i++ {
		h ^= uint32(runID[i])
		h *= 16777619
	}
	return int(h % tokenBusShards)
}

// TokenEvent is one SSE frame of the ephemeral token stream.
type TokenEvent struct {
	Type      string `json:"type"` // "snapshot" | "delta" | "label" | "done"
	Turn      int    `json:"turn,omitempty"`
	Text      string `json:"text,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	// Label — эфемерная суть размышлений (thinking digest): одна фраза на
	// языке пользователя, сгенерированная дешёвой моделью поверх хвоста
	// рассуждений. Как и токены, в журнал не попадает — живёт только в шине
	// и уходит подписчикам (thinking digest, docs/agent-observability.md §5.1
	// механизм C).
	Label string `json:"label,omitempty"`
	// Anchor — якорь языка: текст последнего сообщения пользователя хода,
	// публикуется один раз при старте стрима; digest-воркер определяет по
	// нему язык ответа. В UI не ретранслируется.
	Anchor string `json:"anchor,omitempty"`
	// Tool/Args carry live tool-call streaming: most agent turns produce no
	// answer text at all — the model streams tool-call arguments (JSON) for the
	// whole call. Without publishing those the UI reports "waiting for the
	// first token" while tokens flow invisibly. Args is never rendered as
	// answer content; it feeds liveness/token-rate estimates only.
	Tool string `json:"tool,omitempty"`
	Args string `json:"args,omitempty"`
}

// maxLiveText bounds the replayed live text per run so a runaway generation
// cannot grow the bus without limit. The journal keeps the full record.
const maxLiveText = 256 * 1024

// idleSweep is how long an untouched run entry survives without subscribers;
// entries of crashed runs (nobody publishes, nobody subscribes) are dropped
// lazily on the next Subscribe.
const idleSweep = 30 * time.Minute

type tokenRun struct {
	mu        sync.Mutex
	turn      int
	text      strings.Builder
	reasoning strings.Builder
	anchor    string
	label     string
	tool      string
	args      strings.Builder
	subs      map[chan TokenEvent]struct{}
	closed    bool
	lastSeen  time.Time
}

func NewTokenBus() *TokenBus {
	b := &TokenBus{}
	for i := range b.shards {
		b.shards[i].runs = make(map[string]*tokenRun)
	}
	return b
}

// shardFor resolves the shard owning runID; callers hold no bus locks.
func (b *TokenBus) shardFor(runID string) *tokenShard {
	return &b.shards[tokenShardIndex(runID)]
}

func (b *TokenBus) run(runID string) *tokenRun {
	s := b.shardFor(runID)
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		r = &tokenRun{subs: make(map[chan TokenEvent]struct{}), lastSeen: time.Now()}
		s.runs[runID] = r
	}
	r.lastSeen = time.Now()
	return r
}

// resetLocked starts a new live segment: a turn change drops the accumulated
// text, reasoning, anchor, digest label and tool args — the UI renders one
// live segment per model call.
func (r *tokenRun) resetLocked(turn int) {
	r.turn = turn
	r.text.Reset()
	r.reasoning.Reset()
	r.anchor = ""
	r.label = ""
	r.tool = ""
	r.args.Reset()
}

func (r *tokenRun) broadcastLocked(event TokenEvent) {
	for ch := range r.subs {
		select {
		case ch <- event:
		default: // a slow consumer must not stall the model stream
		}
	}
}

// Publish appends a live delta for the run. A turn change resets the
// accumulated text: the UI renders one live segment per model call. A
// previously closed entry is revived: a publish is proof the run is still
// generating, and a stale close (a terminal-looking describe during a
// restart, a previous SSE connection's sweep) must not poison every later
// model call of the same run — deltas would drop silently and every
// reconnecting UI would get an instant done forever.
func (b *TokenBus) Publish(runID string, turn int, text, reasoning string) {
	r := b.run(runID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		r.closed = false
		r.subs = make(map[chan TokenEvent]struct{})
		r.resetLocked(turn)
	}
	if r.turn != turn {
		r.resetLocked(turn)
	}
	if text != "" && r.text.Len() < maxLiveText {
		r.text.WriteString(text)
	}
	if reasoning != "" && r.reasoning.Len() < maxLiveText {
		r.reasoning.WriteString(reasoning)
	}
	r.broadcastLocked(TokenEvent{Type: "delta", Turn: turn, Text: text, Reasoning: reasoning})
}

// PublishAnchor записывает якорь языка хода (последнее сообщение пользователя,
// укороченное) — вызывается один раз при старте стрима, до первых дельт.
// Закрытая запись не возрождается: якорь после терминала рана бессмыслен.
// Разница ходов на СВЕЖЕЙ записи (дельт ещё не было) усыновляется: без этого
// якорь ранов (ход ≥ 1 при рождении записи с turn 0) терялся всегда.
func (b *TokenBus) PublishAnchor(runID string, turn int, anchor string) {
	r := b.run(runID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.anchor != "" {
		return
	}
	if turn != r.turn {
		// Якорь публикуется ДО первой дельты (publishTokenAnchor перед стримом),
		// а запись рождается с turn 0: у ранов ход ≥ 1, и без усыновления хода
		// свежей записью якорь молча терялся на каждом первом вызове модели.
		// Усыновление безопасно, пока сегмент пуст — реальный ход перезапишет
		// turn при первой дельте без сброса (resetLocked не вызывается).
		if r.text.Len() != 0 || r.reasoning.Len() != 0 || r.args.Len() != 0 || r.tool != "" {
			return
		}
		r.turn = turn
	}
	r.anchor = anchor
}

// PublishLabel обновляет эфемерную суть размышлений хода (thinking digest).
// Лейбл чужого хода отбрасывается: рассинхрон воркера не должен перезаписать
// свежий сегмент. Подписчики получают событие "label".
func (b *TokenBus) PublishLabel(runID string, turn int, label string) {
	r := b.run(runID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || turn != r.turn {
		return
	}
	r.label = label
	r.broadcastLocked(TokenEvent{Type: "label", Turn: turn, Label: label})
}

// ReasoningRun — срез активного размышления для digest-воркера.
type ReasoningRun struct {
	RunID     string
	Turn      int
	Anchor    string
	Reasoning string
}

// ReasoningRuns перечисляет активные (незакрытые, с подписчиками) записи шины
// с накопленным размышлением не короче minLen. Подписчики обязательны:
// лейблы генерируются только для тех ходов, на которые кто-то смотрит, —
// иначе воркер жёг бы бюджет впустую. Номер хода фильтром не служит: прямые
// ходы диалога живут на turn 0 (один сегмент на весь ход, см. Publish), и
// требование turn > 0 исключало бы их из дайджеста молча.
func (b *TokenBus) ReasoningRuns(minLen int) []ReasoningRun {
	var out []ReasoningRun
	for i := range b.shards {
		s := &b.shards[i]
		s.mu.Lock()
		for id, r := range s.runs {
			r.mu.Lock()
			if !r.closed && len(r.subs) > 0 && r.reasoning.Len() >= minLen {
				out = append(out, ReasoningRun{
					RunID: id, Turn: r.turn,
					Anchor: r.anchor, Reasoning: r.reasoning.String(),
				})
			}
			r.mu.Unlock()
		}
		s.mu.Unlock()
	}
	return out
}

// PublishTool appends a live tool-call delta. Name is set on the first chunk
// that carries it; later chunks stream argument fragments. Text turns and tool
// turns share the turn-reset semantics. Revives a closed entry like Publish.
func (b *TokenBus) PublishTool(runID string, turn int, name, argsDelta string) {
	r := b.run(runID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		r.closed = false
		r.subs = make(map[chan TokenEvent]struct{})
		r.resetLocked(turn)
	}
	if r.turn != turn {
		r.resetLocked(turn)
	}
	if name != "" {
		r.tool = name
	}
	if argsDelta != "" && r.args.Len() < maxLiveText {
		r.args.WriteString(argsDelta)
	}
	r.broadcastLocked(TokenEvent{Type: "delta", Turn: turn, Tool: r.tool, Args: argsDelta})
}

// Close marks the run as finished: subscribers receive a done event and late
// subscribers get done immediately. The closed entry is kept for a while so
// reconnecting UIs learn the run ended; the idle sweep removes it later.
func (b *TokenBus) Close(runID string) {
	r := b.run(runID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	for ch := range r.subs {
		select {
		case ch <- TokenEvent{Type: "done"}:
		default:
		}
		close(ch)
	}
	r.subs = nil
	r.closed = true
}

// Subscribe returns the live channel, a snapshot of the current turn's text
// (so a reconnecting UI does not miss what already streamed) and a cancel
// func. Cancel always drops the entry's subscriber; Close terminates it.
func (b *TokenBus) Subscribe(runID string) (<-chan TokenEvent, TokenEvent, func()) {
	b.sweep()
	r := b.run(runID)
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshot := TokenEvent{Type: "snapshot", Turn: r.turn, Text: r.text.String(), Reasoning: r.reasoning.String(), Anchor: r.anchor, Label: r.label, Tool: r.tool, Args: r.args.String()}
	if r.closed {
		return nil, TokenEvent{Type: "done"}, func() {}
	}
	ch := make(chan TokenEvent, 512)
	r.subs[ch] = struct{}{}
	cancel := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.subs == nil {
			return
		}
		if _, ok := r.subs[ch]; !ok {
			return
		}
		delete(r.subs, ch)
		close(ch)
	}
	return ch, snapshot, cancel
}

// sweep drops entries idle past idleSweep with no subscribers: dead runs of
// crashed or delegated-only workflows whose nobody will ever close. It walks
// the shards one at a time under each shard's own mutex — never a global
// lock — so a sweep in progress does not stall publishers on other shards.
func (b *TokenBus) sweep() {
	now := time.Now()
	for i := range b.shards {
		s := &b.shards[i]
		s.mu.Lock()
		for id, r := range s.runs {
			r.mu.Lock()
			idle := len(r.subs) == 0 && now.Sub(r.lastSeen) > idleSweep
			r.mu.Unlock()
			if idle {
				delete(s.runs, id)
			}
		}
		s.mu.Unlock()
	}
}
