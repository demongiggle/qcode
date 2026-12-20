package llm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"qcode/internal/chatgptoauth"
)

const (
	chatGPTWSMaxAge        = 55 * time.Minute // rotate before OpenAI's 60-minute limit
	chatGPTWSOpenTimeout   = 30 * time.Second
	chatGPTWSEventTimeout  = 10 * time.Minute
	chatGPTWSLockTimeout   = 3 * time.Minute
	chatGPTWSLaneIdleTTL   = 15 * time.Minute
	chatGPTWSCooldown      = 30 * time.Second
	chatGPTWSPingInterval  = 20 * time.Second
	chatGPTWSPingTimeout   = 20 * time.Second
	chatGPTWSMaxLanes      = 64
	chatGPTWSMaxAttempts   = 2
	chatGPTWSMaxReconnects = 1
	chatGPTWSReadLimit     = 64 << 20 // 64 MiB (coder/websocket defaults to 32 KiB)
)

// errWSUnavailable signals that the WebSocket transport could not serve the
// request before any upstream events arrived, so the caller should fall back
// to the HTTP/SSE Responses path.
var errWSUnavailable = errors.New("chatgpt websocket transport unavailable")

// chatGPTWSInternalEvents are WebSocket-only transport metadata events that
// are not part of the Responses stream contract and should be ignored.
var chatGPTWSInternalEvents = map[string]bool{
	"codex.response.metadata":      true,
	"response.metadata":            true,
	"responsesapi.websocket_timing": true,
}

type chatGPTWSDialFunc func(ctx context.Context, wsURL string, headers http.Header) (*websocket.Conn, *http.Response, error)

// chatGPTWSConn wraps one authenticated Responses WebSocket connection.
type chatGPTWSConn struct {
	conn       *websocket.Conn
	generation uint64
	tokenHash  string
	created    time.Time
	maxAge     time.Duration

	closeOnce  sync.Once
	closed     atomic.Bool
	cancelPing context.CancelFunc
}

func newChatGPTWSConn(conn *websocket.Conn, generation uint64, tokenHash string, created time.Time, maxAge, pingInterval, pingTimeout time.Duration) *chatGPTWSConn {
	conn.SetReadLimit(chatGPTWSReadLimit)
	c := &chatGPTWSConn{
		conn:       conn,
		generation: generation,
		tokenHash:  tokenHash,
		created:    created,
		maxAge:     maxAge,
	}
	if pingInterval > 0 {
		pingCtx, cancel := context.WithCancel(context.Background())
		c.cancelPing = cancel
		go c.keepalive(pingCtx, pingInterval, pingTimeout)
	}
	return c
}

func (c *chatGPTWSConn) keepalive(ctx context.Context, interval, timeout time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pCtx, cancel := context.WithTimeout(ctx, timeout)
			err := c.conn.Ping(pCtx)
			cancel()
			if err != nil {
				c.close(websocket.StatusGoingAway, "ping failed")
				return
			}
		}
	}
}

func (c *chatGPTWSConn) expired(now time.Time) bool {
	return now.Sub(c.created) >= c.maxAge
}

func (c *chatGPTWSConn) isClosed() bool {
	return c.closed.Load()
}

func (c *chatGPTWSConn) close(code websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		if c.cancelPing != nil {
			c.cancelPing()
		}
		if c.conn != nil {
			_ = c.conn.Close(code, reason)
		}
	})
}

// chatGPTOutputSig is a content-free comparison signature for one response
// output item so replayed outputs can be recognized and stripped from delta
// continuation frames.
type chatGPTOutputSig struct {
	kind       string
	role       string
	compareKey string
	callID     string
	textDigest string
}

// chatGPTWSLane holds content-free, in-memory continuity state for one
// conversation lane on a WebSocket connection generation.
type chatGPTWSLane struct {
	key        string
	generation uint64
	responseID string
	model      string
	toolsHash  string
	configHash string
	itemHashes []string
	outputs    []chatGPTOutputSig
	usable     bool
	lastUsed   time.Time
}

type chatGPTContinuationPlan struct {
	isContinuation     bool
	reason             string
	inputItems         []any
	previousResponseID string
	strippedItems      int
}

// chatGPTWSTransport maintains one persistent authenticated Responses
// WebSocket connection per chatGPTProvider instance and plans connection-local
// delta continuations using previous_response_id.
//
// SIWC rejects the WebSocket stream_id parameter, so requests on a connection
// are serialized through a single in-flight slot; concurrent callers that
// cannot acquire the slot within lockTimeout fall back to HTTP/SSE.
type chatGPTWSTransport struct {
	baseURL            string
	insecureSkipVerify bool
	dial               chatGPTWSDialFunc

	maxAge       time.Duration
	openTimeout  time.Duration
	eventTimeout time.Duration
	lockTimeout  time.Duration
	laneIdleTTL  time.Duration
	cooldown     time.Duration
	pingInterval time.Duration
	pingTimeout  time.Duration
	now          func() time.Time

	inFlight chan struct{}

	mu         sync.Mutex
	conn       *chatGPTWSConn
	generation uint64
	lanes      map[string]*chatGPTWSLane
	autoSeq    uint64
	retryAfter time.Time
	closed     bool
}

func newChatGPTWSTransport(baseURL string, insecureSkipVerify bool, dial chatGPTWSDialFunc) *chatGPTWSTransport {
	t := &chatGPTWSTransport{
		baseURL:            strings.TrimRight(baseURL, "/"),
		insecureSkipVerify: insecureSkipVerify,
		dial:               dial,
		maxAge:             chatGPTWSMaxAge,
		openTimeout:        chatGPTWSOpenTimeout,
		eventTimeout:       chatGPTWSEventTimeout,
		lockTimeout:        chatGPTWSLockTimeout,
		laneIdleTTL:        chatGPTWSLaneIdleTTL,
		cooldown:           chatGPTWSCooldown,
		pingInterval:       chatGPTWSPingInterval,
		pingTimeout:        chatGPTWSPingTimeout,
		now:                time.Now,
		inFlight:           make(chan struct{}, 1),
		lanes:              map[string]*chatGPTWSLane{},
	}
	if t.dial == nil {
		t.dial = t.defaultDial
	}
	return t
}

func chatGPTWSURL(baseURL string) (string, bool) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/") + "/responses")
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", false
	}
	if u.Host == "" {
		return "", false
	}
	return u.String(), true
}

func (t *chatGPTWSTransport) defaultDial(ctx context.Context, wsURL string, headers http.Header) (*websocket.Conn, *http.Response, error) {
	opts := &websocket.DialOptions{
		HTTPHeader: headers,
	}
	if t.insecureSkipVerify {
		opts.HTTPClient = &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
		}
	}
	return websocket.Dial(ctx, wsURL, opts)
}

func (t *chatGPTWSTransport) Close() error {
	t.mu.Lock()
	t.closed = true
	conn := t.conn
	t.conn = nil
	t.lanes = map[string]*chatGPTWSLane{}
	t.mu.Unlock()
	if conn != nil {
		conn.close(websocket.StatusNormalClosure, "client closing")
	}
	return nil
}

func (t *chatGPTWSTransport) acquire(ctx context.Context) error {
	// Fast non-blocking path first.
	select {
	case t.inFlight <- struct{}{}:
		return nil
	default:
	}
	timer := time.NewTimer(t.lockTimeout)
	defer timer.Stop()
	select {
	case t.inFlight <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errWSUnavailable
	}
}

func (t *chatGPTWSTransport) release() {
	select {
	case <-t.inFlight:
	default:
	}
}

func (t *chatGPTWSTransport) getConn(ctx context.Context, creds chatgptoauth.Tokens) (*chatGPTWSConn, error) {
	now := t.now()
	tokenHash := sha16Text(creds.AccessToken)

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil, errWSUnavailable
	}
	if now.Before(t.retryAfter) {
		t.mu.Unlock()
		return nil, errWSUnavailable
	}
	existing := t.conn
	if existing != nil && !existing.isClosed() && !existing.expired(now) && existing.tokenHash == tokenHash {
		t.mu.Unlock()
		return existing, nil
	}
	t.conn = nil
	t.mu.Unlock()

	if existing != nil {
		existing.close(websocket.StatusNormalClosure, "rotating connection")
	}
	return t.dialFresh(ctx, creds, tokenHash)
}

func (t *chatGPTWSTransport) reconnect(ctx context.Context, dead *chatGPTWSConn, creds chatgptoauth.Tokens) (*chatGPTWSConn, error) {
	tokenHash := sha16Text(creds.AccessToken)
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil, errWSUnavailable
	}
	if t.conn == dead {
		t.conn = nil
	}
	t.mu.Unlock()
	if dead != nil {
		dead.close(websocket.StatusGoingAway, "reconnecting")
	}
	return t.dialFresh(ctx, creds, tokenHash)
}

func (t *chatGPTWSTransport) dialFresh(ctx context.Context, creds chatgptoauth.Tokens, tokenHash string) (*chatGPTWSConn, error) {
	wsURL, ok := chatGPTWSURL(t.baseURL)
	if !ok {
		return nil, errWSUnavailable
	}
	dialCtx, cancel := context.WithTimeout(ctx, t.openTimeout)
	defer cancel()

	headers := http.Header{
		"Authorization": []string{"Bearer " + creds.AccessToken},
	}
	rawConn, resp, err := t.dial(dialCtx, wsURL, headers)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Surface 401 so chatGPTProvider.Complete can trigger its OAuth
		// refresh + single retry instead of silently entering WS cooldown.
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			var body string
			if resp.Body != nil {
				data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
				_ = resp.Body.Close()
				body = strings.TrimSpace(string(data))
			}
			return nil, &chatGPTStatusError{
				statusCode: resp.StatusCode,
				status:     resp.Status,
				body:       body,
				retryAfter: resp.Header.Get("Retry-After"),
			}
		}
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		t.mu.Lock()
		t.retryAfter = t.now().Add(t.cooldown)
		t.mu.Unlock()
		return nil, errWSUnavailable
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		_ = rawConn.Close(websocket.StatusNormalClosure, "transport closed")
		return nil, errWSUnavailable
	}
	t.generation++
	gen := t.generation
	wrapped := newChatGPTWSConn(rawConn, gen, tokenHash, t.now(), t.maxAge, t.pingInterval, t.pingTimeout)
	t.conn = wrapped
	t.retryAfter = time.Time{}
	t.mu.Unlock()
	return wrapped, nil
}

// complete executes one Responses turn over the persistent WebSocket, planning
// a delta continuation when the request strictly extends the lane's previous
// turn on the same connection generation.
func (t *chatGPTWSTransport) complete(ctx context.Context, creds chatgptoauth.Tokens, body map[string]any, laneKey string, onText StreamCallback) (Response, error) {
	if err := t.acquire(ctx); err != nil {
		return Response{}, err
	}
	defer t.release()

	conn, err := t.getConn(ctx, creds)
	if err != nil {
		return Response{}, err
	}

	rawItems, _ := body["input"].([]any)
	itemHashes := hashChatGPTInputItems(rawItems)
	model, _ := body["model"].(string)
	toolsHash := hashChatGPTTools(body["tools"])
	configHash := hashChatGPTConfig(body)
	instructionsStr, _ := body["instructions"].(string)
	instructionsPresent := strings.TrimSpace(instructionsStr) != ""

	resolvedKey, lane := t.selectLane(laneKey, conn.generation, model, toolsHash, configHash, itemHashes, instructionsPresent)
	plan := planChatGPTContinuation(rawItems, itemHashes, model, toolsHash, configHash, lane, conn.generation, t.now(), t.laneIdleTTL, instructionsPresent)

	reconnects := 0
	for attempt := 0; attempt < chatGPTWSMaxAttempts; attempt++ {
		frame := buildChatGPTWSFrame(body, plan)
		payload, err := json.Marshal(frame)
		if err != nil {
			return Response{}, err
		}

		writeCtx, cancelWrite := context.WithTimeout(ctx, t.eventTimeout)
		writeErr := conn.conn.Write(writeCtx, websocket.MessageText, payload)
		cancelWrite()
		if writeErr != nil {
			if ctx.Err() != nil {
				t.invalidateLane(resolvedKey)
				conn.close(websocket.StatusGoingAway, "request canceled")
				return Response{}, ctx.Err()
			}
			conn.close(websocket.StatusGoingAway, "write failed")
			if attempt+1 < chatGPTWSMaxAttempts && reconnects < chatGPTWSMaxReconnects {
				reconnects++
				nextConn, reconnErr := t.reconnect(ctx, conn, creds)
				if reconnErr != nil {
					return Response{}, reconnErr
				}
				conn = nextConn
				plan = fullChatGPTContinuationPlan(rawItems, "reconnected")
				continue
			}
			return Response{}, errWSUnavailable
		}

		resp, parser, wsErr, outcome := t.readResponse(ctx, conn, onText)
		switch outcome {
		case wsOutcomeDone:
			t.recordLane(resolvedKey, conn.generation, resp.ResponseID, model, toolsHash, configHash, itemHashes, parser.effectiveOutput())
			return resp, nil

		case wsOutcomeLaneError:
			t.invalidateLane(resolvedKey)
			if plan.isContinuation && attempt+1 < chatGPTWSMaxAttempts {
				plan = fullChatGPTContinuationPlan(rawItems, "previous_response_invalid")
				continue
			}
			return resp, wsErr

		case wsOutcomeConnLimit:
			t.invalidateLane(resolvedKey)
			if attempt+1 < chatGPTWSMaxAttempts && reconnects < chatGPTWSMaxReconnects {
				reconnects++
				nextConn, reconnErr := t.reconnect(ctx, conn, creds)
				if reconnErr != nil {
					return Response{}, reconnErr
				}
				conn = nextConn
				plan = fullChatGPTContinuationPlan(rawItems, "connection_limit")
				continue
			}
			return resp, wsErr

		case wsOutcomePreStreamDrop:
			t.invalidateLane(resolvedKey)
			conn.close(websocket.StatusGoingAway, "dropped before first event")
			if attempt+1 < chatGPTWSMaxAttempts && reconnects < chatGPTWSMaxReconnects {
				reconnects++
				nextConn, reconnErr := t.reconnect(ctx, conn, creds)
				if reconnErr != nil {
					return Response{}, reconnErr
				}
				conn = nextConn
				plan = fullChatGPTContinuationPlan(rawItems, "reconnected")
				continue
			}
			return Response{}, errWSUnavailable

		case wsOutcomeTerminalError:
			t.invalidateLane(resolvedKey)
			return resp, wsErr

		case wsOutcomeStreamAbort:
			t.invalidateLane(resolvedKey)
			conn.close(websocket.StatusGoingAway, "stream aborted")
			return resp, wsErr
		}
	}
	return Response{}, errWSUnavailable
}

type wsReadOutcome uint8

const (
	wsOutcomeDone wsReadOutcome = iota
	wsOutcomeLaneError
	wsOutcomeConnLimit
	wsOutcomePreStreamDrop
	wsOutcomeTerminalError
	wsOutcomeStreamAbort
)

type wsErrorEnvelope struct {
	Type    string `json:"type"`
	Status  int    `json:"status"`
	Message string `json:"message"`
	Error   *struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Param   string `json:"param"`
		Message string `json:"message"`
	} `json:"error"`
}

func (e wsErrorEnvelope) isLaneError() bool {
	if e.Error == nil {
		return false
	}
	if e.Error.Code == "previous_response_not_found" || e.Error.Param == "previous_response_id" {
		return true
	}
	return e.Error.Type == "invalid_request_error" && strings.Contains(strings.ToLower(e.Error.Message), "previous_response_id")
}

func (e wsErrorEnvelope) isConnectionLimitError() bool {
	return e.Error != nil && e.Error.Code == "websocket_connection_limit_reached"
}

func (e wsErrorEnvelope) toStatusError(raw []byte) *chatGPTStatusError {
	code := e.Status
	if code < 400 || code > 599 {
		if e.Error != nil && e.Error.Type == "invalid_request_error" {
			code = http.StatusBadRequest
		} else {
			code = http.StatusBadGateway
		}
	}
	statusText := fmt.Sprintf("%d %s", code, http.StatusText(code))
	return &chatGPTStatusError{
		statusCode: code,
		status:     strings.TrimSpace(statusText),
		body:       strings.TrimSpace(string(raw)),
	}
}

func (t *chatGPTWSTransport) readResponse(ctx context.Context, conn *chatGPTWSConn, onText StreamCallback) (Response, *responsesEventParser, error, wsReadOutcome) {
	parser := newResponsesEventParser(onText)
	receivedEvent := false

	for {
		readCtx, cancel := context.WithTimeout(ctx, t.eventTimeout)
		_, raw, err := conn.conn.Read(readCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return parser.finalize(), parser, ctx.Err(), wsOutcomeStreamAbort
			}
			if !receivedEvent {
				return Response{}, parser, err, wsOutcomePreStreamDrop
			}
			return parser.finalize(), parser, fmt.Errorf("chatgpt websocket stream interrupted: %w", err), wsOutcomeStreamAbort
		}

		var peek struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &peek); err != nil {
			if !receivedEvent {
				return Response{}, parser, err, wsOutcomePreStreamDrop
			}
			return parser.finalize(), parser, fmt.Errorf("decode Responses websocket event: %w", err), wsOutcomeStreamAbort
		}

		if chatGPTWSInternalEvents[peek.Type] {
			continue
		}

		if peek.Type == "error" {
			var env wsErrorEnvelope
			_ = json.Unmarshal(raw, &env)
			statusErr := env.toStatusError(raw)
			if !receivedEvent {
				if env.isLaneError() {
					return Response{}, parser, statusErr, wsOutcomeLaneError
				}
				if env.isConnectionLimitError() {
					return Response{}, parser, statusErr, wsOutcomeConnLimit
				}
				return Response{}, parser, statusErr, wsOutcomeTerminalError
			}
			return parser.finalize(), parser, statusErr, wsOutcomeTerminalError
		}

		receivedEvent = true
		terminal, err := parser.feed(raw)
		if err != nil {
			var failed *ResponsesFailedError
			var incomplete *ResponsesIncompleteError
			if errors.As(err, &failed) {
				return failed.Response, parser, err, wsOutcomeTerminalError
			}
			if errors.As(err, &incomplete) {
				return incomplete.Response, parser, err, wsOutcomeTerminalError
			}
			return parser.finalize(), parser, err, wsOutcomeStreamAbort
		}
		if terminal {
			resp, finishErr := parser.finish()
			if finishErr != nil {
				return resp, parser, finishErr, wsOutcomeTerminalError
			}
			return resp, parser, nil, wsOutcomeDone
		}
	}
}

func (t *chatGPTWSTransport) selectLane(laneKey string, generation uint64, model, toolsHash, configHash string, itemHashes []string, instructionsPresent bool) (string, *chatGPTWSLane) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if laneKey != "" {
		if lane, ok := t.lanes[laneKey]; ok {
			copyLane := *lane
			return laneKey, &copyLane
		}
		return laneKey, nil
	}
	var bestKey string
	var best *chatGPTWSLane
	for key, lane := range t.lanes {
		if best != nil && len(lane.itemHashes) <= len(best.itemHashes) {
			continue
		}
		if chatGPTContinuationBlockReason(itemHashes, model, toolsHash, configHash, lane, generation, now, t.laneIdleTTL, instructionsPresent) == "" {
			bestKey = key
			best = lane
		}
	}
	if best != nil {
		copyLane := *best
		return bestKey, &copyLane
	}
	t.autoSeq++
	return fmt.Sprintf("auto-%d", t.autoSeq), nil
}

func (t *chatGPTWSTransport) recordLane(key string, generation uint64, responseID, model, toolsHash, configHash string, itemHashes []string, outputs []json.RawMessage) {
	sigs := buildOutputSigs(outputs)
	t.mu.Lock()
	defer t.mu.Unlock()
	lane, ok := t.lanes[key]
	if !ok {
		lane = &chatGPTWSLane{key: key}
		t.lanes[key] = lane
	}
	lane.generation = generation
	lane.lastUsed = t.now()
	lane.model = model
	lane.toolsHash = toolsHash
	lane.configHash = configHash
	if responseID != "" && len(sigs) > 0 {
		lane.responseID = responseID
		lane.itemHashes = append([]string(nil), itemHashes...)
		lane.outputs = sigs
		lane.usable = true
	} else {
		lane.usable = false
	}
	t.pruneLanesLocked()
}

func (t *chatGPTWSTransport) invalidateLane(key string) {
	t.mu.Lock()
	if lane, ok := t.lanes[key]; ok {
		lane.usable = false
	}
	t.mu.Unlock()
}

func (t *chatGPTWSTransport) pruneLanesLocked() {
	if len(t.lanes) <= chatGPTWSMaxLanes {
		return
	}
	now := t.now()
	for len(t.lanes) > chatGPTWSMaxLanes {
		var oldestKey string
		var oldestTime time.Time
		for key, lane := range t.lanes {
			if oldestKey == "" || lane.lastUsed.Before(oldestTime) {
				oldestKey = key
				oldestTime = lane.lastUsed
			}
		}
		if oldestKey == "" {
			break
		}
		// Evict idle lanes first, or the least recently used lane if still over cap.
		if now.Sub(oldestTime) > t.laneIdleTTL || len(t.lanes) > chatGPTWSMaxLanes {
			delete(t.lanes, oldestKey)
		}
	}
}

func buildChatGPTWSFrame(body map[string]any, plan chatGPTContinuationPlan) map[string]any {
	frame := make(map[string]any, len(body)+2)
	for k, v := range body {
		switch k {
		case "stream", "stream_options", "stream_id", "input", "previous_response_id":
			continue
		}
		frame[k] = v
	}
	frame["type"] = "response.create"
	frame["store"] = false
	frame["input"] = plan.inputItems
	if plan.isContinuation && plan.previousResponseID != "" {
		frame["previous_response_id"] = plan.previousResponseID
	}
	return frame
}

func fullChatGPTContinuationPlan(items []any, reason string) chatGPTContinuationPlan {
	return chatGPTContinuationPlan{
		isContinuation: false,
		reason:         reason,
		inputItems:     items,
	}
}

func chatGPTContinuationBlockReason(itemHashes []string, model, toolsHash, configHash string, lane *chatGPTWSLane, generation uint64, now time.Time, idleTTL time.Duration, instructionsPresent bool) string {
	if instructionsPresent {
		// Continuation frames omit top-level instructions so per-request
		// instructions are neither duplicated nor silently dropped.
		return "instructions_present"
	}
	if lane == nil {
		return "no_lane"
	}
	if !lane.usable {
		return "lane_unusable"
	}
	if lane.generation != generation {
		return "connection_changed"
	}
	if lane.responseID == "" {
		return "no_previous_response"
	}
	if now.Sub(lane.lastUsed) > idleTTL {
		return "lane_idle"
	}
	if lane.model != model {
		return "model_changed"
	}
	if lane.toolsHash != toolsHash {
		return "tools_changed"
	}
	if lane.configHash != configHash {
		return "config_changed"
	}
	if len(itemHashes) <= len(lane.itemHashes) {
		return "no_new_items"
	}
	for i, prev := range lane.itemHashes {
		if itemHashes[i] != prev {
			return "prefix_mismatch"
		}
	}
	return ""
}

func planChatGPTContinuation(currentItems []any, itemHashes []string, model, toolsHash, configHash string, lane *chatGPTWSLane, generation uint64, now time.Time, idleTTL time.Duration, instructionsPresent bool) chatGPTContinuationPlan {
	if reason := chatGPTContinuationBlockReason(itemHashes, model, toolsHash, configHash, lane, generation, now, idleTTL, instructionsPresent); reason != "" {
		return fullChatGPTContinuationPlan(currentItems, reason)
	}
	delta := currentItems[len(lane.itemHashes):]
	remaining, stripped, ok := stripReplayedChatGPTOutputs(delta, lane.outputs)
	if !ok {
		return fullChatGPTContinuationPlan(currentItems, "ambiguous_replay")
	}
	if len(remaining) == 0 {
		return fullChatGPTContinuationPlan(currentItems, "no_new_items")
	}
	return chatGPTContinuationPlan{
		isContinuation:     true,
		inputItems:         remaining,
		previousResponseID: lane.responseID,
		strippedItems:      stripped,
	}
}

func stripReplayedChatGPTOutputs(delta []any, outputs []chatGPTOutputSig) ([]any, int, bool) {
	if len(outputs) == 0 {
		return delta, 0, true
	}
	index := 0
	consumed := 0
	for index < len(delta) && consumed < len(outputs) {
		matchPos := -1
		for pos := consumed; pos < len(outputs); pos++ {
			if matchesChatGPTOutput(delta[index], outputs[pos]) {
				matchPos = pos
				break
			}
		}
		if matchPos < 0 {
			break
		}
		consumed = matchPos + 1
		index++
	}
	// If any remaining item still matches an unconsumed output signature, the
	// caller's history is not a clean append-only extension.
	for _, item := range delta[index:] {
		for _, sig := range outputs[consumed:] {
			if matchesChatGPTOutput(item, sig) {
				return nil, 0, false
			}
		}
	}
	return delta[index:], index, true
}

func buildOutputSigs(outputs []json.RawMessage) []chatGPTOutputSig {
	sigs := make([]chatGPTOutputSig, 0, len(outputs))
	for _, raw := range outputs {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			continue
		}
		if sig, ok := outputSigFromMap(m); ok {
			sigs = append(sigs, sig)
		}
	}
	return sigs
}

func normalizeInputItemMap(item any) map[string]any {
	switch v := item.(type) {
	case map[string]any:
		return v
	case json.RawMessage:
		var m map[string]any
		if json.Unmarshal(v, &m) == nil {
			return m
		}
	default:
		data, err := json.Marshal(v)
		if err == nil {
			var m map[string]any
			if json.Unmarshal(data, &m) == nil {
				return m
			}
		}
	}
	return nil
}

func itemKind(m map[string]any) string {
	if typ, ok := m["type"].(string); ok && typ != "" {
		return typ
	}
	if _, ok := m["role"].(string); ok {
		return "message"
	}
	return ""
}

func outputSigFromMap(m map[string]any) (chatGPTOutputSig, bool) {
	kind := itemKind(m)
	if kind == "" {
		return chatGPTOutputSig{}, false
	}
	var callID string
	if kind == "function_call" || kind == "function_call_output" {
		if id, ok := m["call_id"].(string); ok {
			callID = id
		}
	}
	var role string
	var textDigest string
	if kind == "message" {
		if r, ok := m["role"].(string); ok {
			role = r
		}
		textDigest = messageTextDigest(m)
	}
	return chatGPTOutputSig{
		kind:       kind,
		role:       role,
		compareKey: itemCompareKey(kind, m),
		callID:     callID,
		textDigest: textDigest,
	}, true
}

func matchesChatGPTOutput(item any, sig chatGPTOutputSig) bool {
	m := normalizeInputItemMap(item)
	if m == nil {
		return false
	}
	kind := itemKind(m)
	if kind != sig.kind {
		return false
	}
	if sig.role != "" {
		r, _ := m["role"].(string)
		if r != sig.role {
			return false
		}
	}
	if sig.callID != "" {
		id, _ := m["call_id"].(string)
		return id == sig.callID
	}
	if itemCompareKey(kind, m) == sig.compareKey {
		return true
	}
	return sig.textDigest != "" && messageTextDigest(m) == sig.textDigest
}

func itemCompareKey(kind string, m map[string]any) string {
	var fields []string
	switch kind {
	case "message":
		fields = []string{"role", "content"}
	case "function_call":
		fields = []string{"type", "call_id", "name", "arguments"}
	case "function_call_output":
		fields = []string{"type", "call_id", "output"}
	default:
		return sha16Bytes(canonicalJSON(m))
	}
	proj := make(map[string]any, len(fields)+1)
	proj["type"] = kind
	for _, f := range fields {
		if v, ok := m[f]; ok {
			proj[f] = v
		}
	}
	return sha16Bytes(canonicalJSON(proj))
}

func messageTextDigest(m map[string]any) string {
	content, ok := m["content"]
	if !ok {
		return ""
	}
	var parts []string
	switch c := content.(type) {
	case string:
		parts = append(parts, c)
	case []any:
		for _, elem := range c {
			if part, ok := elem.(map[string]any); ok {
				if text, ok := part["text"].(string); ok {
					parts = append(parts, text)
				}
			}
		}
	case []map[string]any:
		for _, part := range c {
			if text, ok := part["text"].(string); ok {
				parts = append(parts, text)
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return sha16Text(strings.Join(parts, "\x00"))
}

func hashChatGPTInputItems(items []any) []string {
	hashes := make([]string, len(items))
	for i, item := range items {
		hashes[i] = sha16Bytes(canonicalJSON(item))
	}
	return hashes
}

func hashChatGPTTools(tools any) string {
	if tools == nil {
		return ""
	}
	return sha16Bytes(canonicalJSON(tools))
}

// hashChatGPTConfig covers top-level prefix-affecting request settings other
// than model, tools, and input. Diagnostics-only comparison_response_id is
// excluded so enabling QCODE_RESPONSES_DIAGNOSTICS does not break continuation.
func hashChatGPTConfig(body map[string]any) string {
	cfg := map[string]any{}
	for _, key := range []string{"reasoning", "text", "service_tier", "include", "prompt_cache_key", "parallel_tool_calls"} {
		if v, ok := body[key]; ok {
			cfg[key] = v
		}
	}
	if opts, ok := body["prompt_cache_options"].(map[string]any); ok {
		if ttl, ok := opts["ttl"]; ok {
			cfg["prompt_cache_ttl"] = ttl
		}
	}
	return sha16Bytes(canonicalJSON(cfg))
}

func canonicalJSON(v any) []byte {
	if raw, ok := v.(json.RawMessage); ok {
		var decoded any
		if json.Unmarshal(raw, &decoded) == nil {
			if out, err := json.Marshal(decoded); err == nil {
				return out
			}
		}
		var compacted bytes.Buffer
		if json.Compact(&compacted, raw) == nil {
			return compacted.Bytes()
		}
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return []byte(fmt.Sprint(v))
	}
	return out
}

func sha16Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func sha16Text(s string) string {
	return sha16Bytes([]byte(s))
}
