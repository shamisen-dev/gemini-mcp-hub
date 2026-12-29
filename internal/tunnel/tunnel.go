package tunnel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
)

const maxChunkBytes = 256 * 1024
const maxRequestBodyBytes = 64 * 1024 * 1024

type inboundMsg struct {
	Type       string            `json:"type"`
	ID         string            `json:"id"`
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Headers    map[string]string `json:"headers"`
	BodyBase64 string            `json:"bodyBase64"`
	Chunked    bool              `json:"chunked,omitempty"`
	DataBase64 string            `json:"dataBase64,omitempty"`
	Body       []byte            `json:"-"`
}

type outboundMsg struct {
	Type       string      `json:"type"`
	ID         string      `json:"id"`
	Status     int         `json:"status,omitempty"`
	Headers    [][2]string `json:"headers,omitempty"`
	DataBase64 string      `json:"dataBase64,omitempty"`
	Error      string      `json:"error,omitempty"`
}

type Status struct {
	Connected       bool   `json:"connected"`
	RelayURL        string `json:"relayUrl"`
	ConnectedSince  string `json:"connectedSince,omitempty"`
	Reconnects      int64  `json:"reconnects"`
	RequestsProxied int64  `json:"requestsProxied"`
	LastError       string `json:"lastError,omitempty"`
}

type Client struct {
	cfgMgr     *config.Manager
	log        *logger.Logger
	httpClient *http.Client
	triggerCh  chan struct{}

	mu             sync.RWMutex
	connected      bool
	connectedSince time.Time
	lastError      string
	cancelActive   context.CancelFunc
	reconnects     atomic.Int64
	proxied        atomic.Int64
}

func New(cfgMgr *config.Manager, log *logger.Logger) *Client {
	return &Client{
		cfgMgr:    cfgMgr,
		log:       log,
		triggerCh: make(chan struct{}, 1),
		httpClient: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 32,
				IdleConnTimeout:     90 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Reconnect wakes the tunnel loop immediately and forces a fresh connection using the latest config.
func (c *Client) Reconnect() {
	c.mu.Lock()
	cancel := c.cancelActive
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	select {
	case c.triggerCh <- struct{}{}:
	default:
	}
}

func (c *Client) Status() Status {
	cfg := c.cfgMgr.Get()
	c.mu.RLock()
	defer c.mu.RUnlock()
	st := Status{
		Connected:       c.connected,
		RelayURL:        cfg.RelayBaseURL,
		Reconnects:      c.reconnects.Load(),
		RequestsProxied: c.proxied.Load(),
		LastError:       c.lastError,
	}
	if c.connected && !c.connectedSince.IsZero() {
		st.ConnectedSince = c.connectedSince.Format(time.RFC3339)
	}
	return st
}

func (c *Client) Run(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		cfg := c.cfgMgr.Get()
		if cfg.RelayBaseURL == "" || cfg.RelayAdminToken == "" {
			c.setState(false, "relayBaseUrl or relayAdminToken not configured")
			c.log.Warn("tunnel", "Cloudflare relay not configured; waiting for setup")
			select {
			case <-ctx.Done():
				return
			case <-c.triggerCh:
				backoff = time.Second
				continue
			case <-time.After(10 * time.Second):
				continue
			}
		}

		if cfg.IsPublicCircuitActive() {
			c.setState(false, "public circuit breaker active")
			c.log.Warn("tunnel", "Public relay circuit breaker is open; skipping outbound connection")
			select {
			case <-ctx.Done():
				return
			case <-c.triggerCh:
				backoff = time.Second
				continue
			case <-time.After(5 * time.Second):
				continue
			}
		}
		wsURL := strings.Replace(cfg.RelayBaseURL, "https://", "wss://", 1)
		wsURL = strings.Replace(wsURL, "http://", "ws://", 1)
		wsURL = strings.TrimRight(wsURL, "/") + "/__tunnel"

		connStart := time.Now()
		attemptCtx, attemptCancel := context.WithCancel(ctx)
		c.mu.Lock()
		c.cancelActive = attemptCancel
		c.mu.Unlock()
		err := c.connectAndServe(attemptCtx, wsURL, cfg.RelayAdminToken, cfg.Host, cfg.Port)
		attemptCancel()
		c.mu.Lock()
		c.cancelActive = nil
		c.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if time.Since(connStart) > 10*time.Second {
			backoff = time.Second
		}
		// If a manual Reconnect() was triggered, retry immediately without backoff.
		select {
		case <-c.triggerCh:
			backoff = time.Second
			continue
		default:
		}
		c.reconnects.Add(1)
		errMsg := ""
		if err != nil {
			errMsg = err.Error()
		}
		c.setState(false, errMsg)
		c.log.Warn("tunnel", "Disconnected from Cloudflare relay; reconnecting", map[string]any{
			"error":      errMsg,
			"backoff_ms": backoff.Milliseconds(),
		})
		select {
		case <-ctx.Done():
			return
		case <-c.triggerCh:
			backoff = time.Second
			continue
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 15*time.Second {
			backoff = 15 * time.Second
		}
	}
}

func (c *Client) setState(connected bool, lastErr string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connected = connected
	if connected {
		c.connectedSince = time.Now()
		c.lastError = ""
	} else if lastErr != "" {
		c.lastError = lastErr
	}
}

func (c *Client) connectAndServe(ctx context.Context, wsURL, token, localHost string, localPort int) error {
	dialer := websocket.Dialer{
		HandshakeTimeout: 15 * time.Second,
		Proxy:            http.ProxyFromEnvironment,
	}
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+token)

	c.log.Info("tunnel", "Connecting to Cloudflare Durable Object relay", map[string]any{"url": wsURL})
	conn, resp, err := dialer.DialContext(ctx, wsURL, hdr)
	if err != nil {
		if resp != nil {
			return fmt.Errorf("dial failed (HTTP %d): %w", resp.StatusCode, err)
		}
		return err
	}
	defer conn.Close()

	c.setState(true, "")
	c.log.Info("tunnel", "Connected to permanent Cloudflare relay", map[string]any{
		"endpoint": c.cfgMgr.Get().MaskedEndpointURL(),
	})

	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()

	var writeMu sync.Mutex
	sendText := func(data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return conn.WriteMessage(websocket.TextMessage, data)
	}
	sendJSON := func(m outboundMsg) error {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		return sendText(b)
	}

	var activeMu sync.Mutex
	active := make(map[string]context.CancelFunc)
	var bodyMu sync.Mutex
	type pendingBody struct {
		msg  inboundMsg
		data bytes.Buffer
	}
	pendingBodies := make(map[string]*pendingBody)
	defer func() {
		activeMu.Lock()
		for _, fn := range active {
			fn()
		}
		activeMu.Unlock()
	}()

	startRequest := func(m inboundMsg) {
		if m.ID == "" {
			return
		}
		reqCtx, reqCancel := context.WithCancel(connCtx)
		activeMu.Lock()
		active[m.ID] = reqCancel
		activeMu.Unlock()
		go func(m inboundMsg, rctx context.Context, rcancel context.CancelFunc) {
			defer func() {
				rcancel()
				activeMu.Lock()
				delete(active, m.ID)
				activeMu.Unlock()
			}()
			c.proxyRequest(rctx, localHost, localPort, m, sendJSON)
		}(m, reqCtx, reqCancel)
	}

	lastPong := atomic.Int64{}
	lastPong.Store(time.Now().UnixNano())

	// Fast keepalive ping loop (15s interval + 8s pong watchdog for instant wake-from-sleep recovery)
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
				sentAt := time.Now().UnixNano()
				if err := sendText([]byte("ping")); err != nil {
					cancelConn()
					_ = conn.Close()
					return
				}
				select {
				case <-connCtx.Done():
					return
				case <-time.After(8 * time.Second):
					if lastPong.Load() < sentAt {
						c.log.Warn("tunnel", "Keepalive pong timeout (possible sleep/network change); reconnecting immediately")
						cancelConn()
						_ = conn.Close()
						return
					}
				}
			}
		}
	}()

	// Close conn if parent ctx canceled
	go func() {
		<-connCtx.Done()
		_ = conn.Close()
	}()

	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		lastPong.Store(time.Now().UnixNano())
		if mt != websocket.TextMessage {
			continue
		}
		if string(data) == "pong" {
			continue
		}
		var msg inboundMsg
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "req":
			if msg.ID == "" {
				continue
			}
			if msg.Chunked {
				bodyMu.Lock()
				pendingBodies[msg.ID] = &pendingBody{msg: msg}
				bodyMu.Unlock()
				continue
			}
			startRequest(msg)

		case "req_body":
			raw, err := base64.StdEncoding.DecodeString(msg.DataBase64)
			if err != nil {
				bodyMu.Lock()
				delete(pendingBodies, msg.ID)
				bodyMu.Unlock()
				_ = sendJSON(outboundMsg{Type: "res_err", ID: msg.ID, Error: "invalid request body chunk"})
				continue
			}
			bodyMu.Lock()
			pb := pendingBodies[msg.ID]
			if pb != nil {
				if pb.data.Len()+len(raw) > maxRequestBodyBytes {
					delete(pendingBodies, msg.ID)
					bodyMu.Unlock()
					_ = sendJSON(outboundMsg{Type: "res_err", ID: msg.ID, Error: "request body too large"})
					continue
				}
				pb.data.Write(raw)
			}
			bodyMu.Unlock()

		case "req_end":
			bodyMu.Lock()
			pb := pendingBodies[msg.ID]
			delete(pendingBodies, msg.ID)
			bodyMu.Unlock()
			if pb != nil {
				m := pb.msg
				m.Chunked = false
				m.Body = pb.data.Bytes()
				startRequest(m)
			}

		case "abort":
			activeMu.Lock()
			if cancel, ok := active[msg.ID]; ok {
				cancel()
				delete(active, msg.ID)
			}
			activeMu.Unlock()
			bodyMu.Lock()
			delete(pendingBodies, msg.ID)
			bodyMu.Unlock()
		}
	}
}

func (c *Client) proxyRequest(ctx context.Context, host string, port int, msg inboundMsg, sendJSON func(outboundMsg) error) {
	c.proxied.Add(1)
	targetURL := fmt.Sprintf("http://%s:%d%s", host, port, msg.Path)

	var bodyReader io.Reader
	if msg.Method != http.MethodGet && msg.Method != http.MethodHead {
		raw := msg.Body
		if len(raw) == 0 && msg.BodyBase64 != "" {
			decoded, err := base64.StdEncoding.DecodeString(msg.BodyBase64)
			if err != nil {
				_ = sendJSON(outboundMsg{Type: "res_err", ID: msg.ID, Error: "invalid body base64"})
				return
			}
			raw = decoded
		}
		if len(raw) > 0 {
			bodyReader = bytes.NewReader(raw)
		}
	}

	req, err := http.NewRequestWithContext(ctx, msg.Method, targetURL, bodyReader)
	if err != nil {
		_ = sendJSON(outboundMsg{Type: "res_err", ID: msg.ID, Error: err.Error()})
		return
	}
	for k, v := range msg.Headers {
		lk := strings.ToLower(k)
		if lk == "host" || lk == "connection" || lk == "content-length" {
			continue
		}
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Error("tunnel", "Local proxy request failed", map[string]any{"path": msg.Path, "error": err.Error()})
			_ = sendJSON(outboundMsg{Type: "res_err", ID: msg.ID, Error: err.Error()})
		}
		return
	}
	defer resp.Body.Close()

	var outHdrs [][2]string
	for k, vals := range resp.Header {
		lk := strings.ToLower(k)
		if lk == "transfer-encoding" || lk == "connection" || lk == "keep-alive" {
			continue
		}
		for _, v := range vals {
			outHdrs = append(outHdrs, [2]string{k, v})
		}
	}

	if err := sendJSON(outboundMsg{
		Type:    "res_head",
		ID:      msg.ID,
		Status:  resp.StatusCode,
		Headers: outHdrs,
	}); err != nil {
		return
	}

	buf := make([]byte, maxChunkBytes)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if err := sendJSON(outboundMsg{
				Type:       "res_chunk",
				ID:         msg.ID,
				DataBase64: base64.StdEncoding.EncodeToString(buf[:n]),
			}); err != nil {
				return
			}
		}
		if readErr != nil {
			if readErr != io.EOF && ctx.Err() == nil {
				_ = sendJSON(outboundMsg{Type: "res_err", ID: msg.ID, Error: readErr.Error()})
				return
			}
			break
		}
	}

	_ = sendJSON(outboundMsg{Type: "res_end", ID: msg.ID})
}
