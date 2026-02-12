package websocket

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/ivershuo/wumingmud/internal/config"
	"github.com/ivershuo/wumingmud/internal/engine"
	"github.com/ivershuo/wumingmud/internal/llm"
	"github.com/ivershuo/wumingmud/internal/observability"
	"github.com/ivershuo/wumingmud/internal/storage"
	"gorm.io/gorm"
)

const (
	writeWait      = 10 * time.Second
	pongWait       = 60 * time.Second
	pingPeriod     = (pongWait * 9) / 10
	maxMessageSize = 8192
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

type Server struct {
	engine         *engine.Engine
	llmClient      *llm.Client
	llmTimeout     time.Duration
	httpServer     *http.Server
	rng            *rand.Rand
	sessions       map[string]*Session
	sessionsMu     sync.RWMutex
	playerToConn   map[string]*Session
	playerMu       sync.RWMutex
	sessionTimeout int
}

type Session struct {
	ID          string
	Conn        *websocket.Conn
	PlayerID    string
	Token       string
	TraceID     string
	RequestID   string
	Send        chan []byte
	mu          sync.Mutex
	stateMu     sync.Mutex
	trail       []string
	lastHintAt  time.Time
	lastHintLoc string
	closeOnce   sync.Once
	authedOnce  sync.Once
}

type Message struct {
	Type      string                 `json:"type"`
	Timestamp int64                  `json:"timestamp"`
	TraceID   string                 `json:"trace_id,omitempty"`
	RequestID string                 `json:"request_id,omitempty"`
	Data      map[string]interface{} `json:"data"`
}

type ClientMessage struct {
	Type      string          `json:"type"`
	Timestamp int64           `json:"timestamp"`
	TraceID   string          `json:"trace_id,omitempty"`
	RequestID string          `json:"request_id,omitempty"`
	Data      json.RawMessage `json:"data"`
}

type inferredIntent struct {
	Type      string `json:"type"`
	Direction string `json:"direction"`
	Content   string `json:"content"`
	Target    string `json:"target"`
}

type locationExit struct {
	Target      string
	Description string
}

func NewServer(eng *engine.Engine, sessionTimeout int) *Server {
	var llmClient *llm.Client
	llmTimeout := 8 * time.Second
	llmReady := false
	llmProvider := ""
	llmModel := ""
	llmBaseURL := ""
	llmEnabled := false
	llmHasAPIKey := false
	if cfg := config.Get(); cfg != nil {
		llmProvider = cfg.LLM.Provider
		llmModel = cfg.LLM.Model
		llmBaseURL = cfg.LLM.BaseURL
		llmEnabled = cfg.LLM.Enabled
		llmHasAPIKey = strings.TrimSpace(cfg.LLM.APIKey) != ""
		llmClient = llm.NewClient(&llm.Config{
			Enabled:     cfg.LLM.Enabled,
			Provider:    cfg.LLM.Provider,
			APIKey:      cfg.LLM.APIKey,
			BaseURL:     cfg.LLM.BaseURL,
			Model:       cfg.LLM.Model,
			Timeout:     time.Duration(cfg.LLM.Timeout) * time.Second,
			MaxTokens:   cfg.LLM.MaxTokens,
			Temperature: cfg.LLM.Temperature,
		})
		if cfg.LLM.Timeout > 0 {
			llmTimeout = time.Duration(cfg.LLM.Timeout) * time.Second
		}
		llmReady = cfg.LLM.Enabled && llmHasAPIKey
	}
	observability.Info(context.Background(), "llm.init", observability.Fields{
		"component":       "transport",
		"llm_ready":       llmReady,
		"llm_enabled":     llmEnabled,
		"llm_has_api_key": llmHasAPIKey,
		"llm_provider":    llmProvider,
		"llm_model":       llmModel,
		"llm_base_url":    llmBaseURL,
		"llm_timeout_ms":  llmTimeout.Milliseconds(),
	})

	return &Server{
		engine:         eng,
		llmClient:      llmClient,
		llmTimeout:     llmTimeout,
		rng:            rand.New(rand.NewSource(time.Now().UnixNano())),
		sessions:       make(map[string]*Session),
		playerToConn:   make(map[string]*Session),
		sessionTimeout: sessionTimeout,
	}
}

func (s *Server) Start(host string, port int) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWebSocket)
	mux.HandleFunc("/api/auth/login", s.handleLogin)
	mux.HandleFunc("/api/auth/register", s.handleRegister)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	if host == "" {
		host = "0.0.0.0"
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}

	observability.Info(context.Background(), "server.listen", observability.Fields{
		"component": "transport",
		"addr":      addr,
	})
	s.httpServer = &http.Server{
		Addr:              addr,
		Handler:           observability.HTTPTraceMiddleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s.httpServer.Serve(ln)
}

func (s *Server) Stop() error {
	// 不做优雅重启：直接关闭监听并断开会话，避免长连接阻塞停机。
	if s.httpServer != nil {
		if err := s.httpServer.Close(); err != nil && err != http.ErrServerClosed {
			return err
		}
	}

	s.sessionsMu.RLock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		sessions = append(sessions, session)
	}
	s.sessionsMu.RUnlock()

	for _, session := range sessions {
		s.unregisterSession(session)
	}

	return nil
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		observability.Error(ctx, "ws.upgrade_failed", err, observability.Fields{
			"phase": "ws_connect",
			"path":  r.URL.Path,
		})
		return
	}

	traceID := observability.TraceIDFromContext(ctx)
	requestID := observability.RequestIDFromContext(ctx)
	if queryTraceID := r.URL.Query().Get("trace_id"); queryTraceID != "" {
		traceID = queryTraceID
	}

	session := &Session{
		ID:        uuid.NewString(),
		Conn:      conn,
		Send:      make(chan []byte, 256),
		TraceID:   traceID,
		RequestID: requestID,
	}

	s.sessionsMu.Lock()
	s.sessions[session.ID] = session
	s.sessionsMu.Unlock()

	observability.Info(s.sessionContext(session), "ws.connect.accepted", observability.Fields{
		"phase":      "ws_connect",
		"session_id": session.ID,
		"remote":     r.RemoteAddr,
		"user_agent": r.UserAgent(),
	})

	go s.writePump(session)

	if token := r.URL.Query().Get("token"); token != "" {
		if !s.authenticateSession(session, token, "query") {
			s.unregisterSession(session)
			return
		}
		go s.readPump(session)
		return
	}

	s.waitForAuth(session)
}

func (s *Server) waitForAuth(session *Session) {
	conn := session.Conn
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				observability.Error(s.sessionContext(session), "ws.auth.read_error", err, observability.Fields{
					"phase":      "ws_auth",
					"session_id": session.ID,
				})
			}
			s.unregisterSession(session)
			return
		}

		var msg ClientMessage
		if err := json.Unmarshal(message, &msg); err != nil {
			observability.Error(s.sessionContext(session), "ws.auth.parse_error", err, observability.Fields{
				"phase":      "ws_auth",
				"session_id": session.ID,
			})
			s.sendError(session, "invalid_auth", "Invalid auth message")
			continue
		}

		if msg.Type == "auth" {
			if s.handleAuth(session, msg) {
				go s.readPump(session)
			} else {
				s.unregisterSession(session)
			}
			return
		}
	}
}

func (s *Server) handleAuth(session *Session, msg ClientMessage) bool {
	var authData struct {
		Token string `json:"token"`
	}

	if msg.TraceID != "" {
		session.TraceID = msg.TraceID
	}
	if msg.RequestID != "" {
		session.RequestID = msg.RequestID
	}

	if err := json.Unmarshal(msg.Data, &authData); err != nil {
		s.sendError(session, "invalid_auth", "Invalid auth data")
		return false
	}

	return s.authenticateSession(session, authData.Token, "message")
}

func (s *Server) authenticateSession(session *Session, token, source string) bool {
	sessionRepo := s.engine.GetRepositories().Session
	sessionData, err := sessionRepo.GetByToken(token)
	if err != nil {
		s.sendAuthFailed(session, "invalid_token")
		observability.Error(s.sessionContext(session), "ws.auth.token_invalid", err, observability.Fields{
			"phase":      "ws_auth",
			"session_id": session.ID,
			"source":     source,
		})
		return false
	}

	session.PlayerID = sessionData.PlayerID
	session.Token = token

	s.playerMu.Lock()
	s.playerToConn[session.PlayerID] = session
	s.playerMu.Unlock()

	playerRepo := s.engine.GetRepositories().Player
	player, err := playerRepo.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return false
	}

	if err := playerRepo.UpdateStatus(player.ID, "online"); err != nil {
		observability.Error(s.sessionContext(session), "ws.auth.player_status_update_failed", err, observability.Fields{
			"phase":      "ws_auth",
			"session_id": session.ID,
			"player_id":  session.PlayerID,
		})
	}
	_ = playerRepo.UpdateLastLogin(player.ID)

	session.authedOnce.Do(func() {
		s.engine.GetWorldState().AddPlayer(player)
	})

	s.sendAuthOK(session, player)
	session.stateMu.Lock()
	session.trail = nil
	session.lastHintLoc = ""
	session.lastHintAt = time.Time{}
	session.stateMu.Unlock()
	s.sendRoomUpdate(session, player.LocationID)
	s.broadcastRoomUpdate(player.LocationID)
	s.broadcastOnlineCount()
	s.sendOnboarding(session, player)
	observability.Info(s.sessionContext(session), "ws.auth.ok", observability.Fields{
		"phase":      "ws_auth",
		"session_id": session.ID,
		"player_id":  session.PlayerID,
		"source":     source,
	})

	return true
}

func (s *Server) readPump(session *Session) {
	defer func() {
		s.unregisterSession(session)
	}()

	session.Conn.SetReadLimit(maxMessageSize)
	session.Conn.SetReadDeadline(time.Now().Add(pongWait))
	session.Conn.SetPongHandler(func(string) error {
		session.Conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	for {
		_, message, err := session.Conn.ReadMessage()
		if err != nil {
			break
		}

		if session.PlayerID == "" {
			continue
		}

		var msg ClientMessage
		if err := json.Unmarshal(message, &msg); err != nil {
			s.sendError(session, "invalid_message", "Invalid message format")
			continue
		}
		if msg.TraceID != "" {
			session.TraceID = msg.TraceID
		}
		if msg.RequestID != "" {
			session.RequestID = msg.RequestID
		}
		s.handleClientMessage(session, msg)
	}
}

func (s *Server) writePump(session *Session) {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		_ = session.Conn.Close()
	}()

	for {
		select {
		case message, ok := <-session.Send:
			session.Conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				_ = session.Conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}

			session.mu.Lock()
			if err := session.Conn.WriteMessage(websocket.TextMessage, message); err != nil {
				session.mu.Unlock()
				return
			}
			session.mu.Unlock()

		case <-ticker.C:
			session.Conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := session.Conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleClientMessage(session *Session, msg ClientMessage) {
	switch msg.Type {
	case "ping":
		s.sendPong(session)
	case "move":
		s.handleMove(session, msg)
	case "chat":
		s.handleChat(session, msg)
	case "player_input":
		s.handlePlayerInput(session, msg)
	case "look":
		s.handleLook(session)
	case "help":
		s.handleHelp(session)
	case "status":
		s.handleStatus(session)
	case "inventory":
		s.handleInventory(session)
	case "quest_list":
		s.handleQuestList(session)
	case "npc_talk":
		s.handleNPCTalk(session, msg)
	case "quest_accept":
		s.handleQuestAccept(session, msg)
	case "combat_attack":
		s.handleCombatAttack(session, msg)
	default:
		observability.Info(s.sessionContext(session), "ws.message.unknown_type", observability.Fields{
			"phase":        "ws_message",
			"session_id":   session.ID,
			"player_id":    session.PlayerID,
			"message_type": msg.Type,
		})
	}
}

func (s *Server) handleMove(session *Session, msg ClientMessage) {
	var moveData struct {
		Direction string `json:"direction"`
	}

	if err := json.Unmarshal(msg.Data, &moveData); err != nil {
		s.sendError(session, "invalid_move", "Invalid move data")
		return
	}

	playerRepo := s.engine.GetRepositories().Player
	player, err := playerRepo.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}

	direction := strings.ToLower(strings.TrimSpace(moveData.Direction))
	oldLocation := player.LocationID
	exits := s.getLocationExits(player.LocationID)
	exit, ok := exits[direction]
	if !ok {
		s.sendWorldEvent(session, "system", "这个方向没有路。")
		return
	}

	if err := playerRepo.UpdateLocation(session.PlayerID, exit.Target); err != nil {
		s.sendError(session, "move_failed", "Move failed")
		return
	}
	s.pushTrail(session, oldLocation)
	s.engine.GetWorldState().UpdatePlayerLocation(session.PlayerID, exit.Target)

	s.sendRoomUpdate(session, exit.Target)
	s.broadcastRoomUpdate(oldLocation)
	s.broadcastRoomUpdate(exit.Target)
	s.sendWorldEvent(session, "narrative", fmt.Sprintf("你向%s前行。", direction))
}

func (s *Server) handleChat(session *Session, msg ClientMessage) {
	var chatData struct {
		Channel string `json:"channel"`
		Content string `json:"content"`
		Target  string `json:"target"`
	}

	if err := json.Unmarshal(msg.Data, &chatData); err != nil {
		s.sendError(session, "invalid_chat", "Invalid chat data")
		return
	}

	content := strings.TrimSpace(chatData.Content)
	if content == "" {
		return
	}

	channel := chatData.Channel
	if channel == "" {
		channel = "room"
	}

	chatRepo := s.engine.GetRepositories().Chat
	_ = chatRepo.Create(&storage.ChatHistory{
		ID:        uuid.NewString(),
		Type:      channel,
		SenderID:  session.PlayerID,
		Content:   content,
		CreatedAt: time.Now(),
	})

	player, _ := s.engine.GetRepositories().Player.GetByID(session.PlayerID)
	senderName := "你"
	senderID := session.PlayerID
	if player != nil {
		senderName = player.Name
		senderID = player.ID
	}

	switch channel {
	case "room":
		player, err := s.engine.GetRepositories().Player.GetByID(session.PlayerID)
		if err != nil {
			s.sendChatMessage(session, "room", senderID, senderName, content)
			return
		}
		s.broadcastRoomChat(player.LocationID, senderID, senderName, content)
	case "private":
		target := strings.TrimSpace(chatData.Target)
		if target == "" {
			s.sendWorldEvent(session, "system", "私聊需要目标名：/tell 目标 内容")
			return
		}
		s.sendPrivateChat(session, target, senderID, senderName, content)
	default:
		s.sendChatMessage(session, channel, senderID, senderName, content)
	}
}

func (s *Server) handlePlayerInput(session *Session, msg ClientMessage) {
	var inputData struct {
		Text string `json:"text"`
	}

	if err := json.Unmarshal(msg.Data, &inputData); err != nil {
		s.sendError(session, "invalid_input", "Invalid player input data")
		return
	}

	text := strings.TrimSpace(inputData.Text)
	if text == "" {
		return
	}

	lower := strings.ToLower(text)
	if isReturnIntent(text) {
		s.handleReturnPrevious(session)
		return
	}
	if isRecallIntent(text) {
		s.handleRecall(session)
		return
	}
	if npc := parseNPCFromInput(text); npc != "" {
		s.dispatchNPCTalk(session, msg, npc)
		return
	}

	if questID := parseQuestFromInput(text); questID != "" {
		s.dispatchQuestAccept(session, msg, questID)
		return
	}

	if target := parseCombatTarget(text); target != "" {
		s.dispatchCombatAttack(session, msg, target)
		return
	}

	if inferred := s.inferIntentWithLLM(session, text); inferred != nil {
		if inferred.Direction != "" {
			s.dispatchMove(session, msg, inferred.Direction)
			return
		}
		switch inferred.Type {
		case "look":
			s.handleLook(session)
			return
		case "help":
			s.handleHelp(session)
			return
		case "status":
			s.handleStatus(session)
			return
		case "inventory":
			s.handleInventory(session)
			return
		case "quest_list":
			s.handleQuestList(session)
			return
		case "chat":
			if strings.TrimSpace(inferred.Content) != "" {
				s.dispatchChat(session, msg, inferred.Content, "room")
				return
			}
		case "npc_talk":
			if strings.TrimSpace(inferred.Target) != "" {
				s.dispatchNPCTalk(session, msg, inferred.Target)
				return
			}
		case "quest_accept":
			if strings.TrimSpace(inferred.Target) != "" {
				s.dispatchQuestAccept(session, msg, inferred.Target)
				return
			}
		case "combat_attack":
			if strings.TrimSpace(inferred.Target) != "" {
				s.dispatchCombatAttack(session, msg, inferred.Target)
				return
			}
		}
	}

	directionMap := map[string]string{
		"north": "north", "n": "north", "北": "north", "向北": "north", "往北": "north",
		"south": "south", "s": "south", "南": "south", "向南": "south", "往南": "south",
		"east": "east", "e": "east", "东": "east", "向东": "east", "往东": "east",
		"west": "west", "w": "west", "西": "west", "向西": "west", "往西": "west",
		"up": "up", "u": "up", "上": "up",
		"down": "down", "d": "down", "下": "down",
	}

	if dir, ok := directionMap[lower]; ok {
		s.dispatchMove(session, msg, dir)
		return
	}
	for token, dir := range directionMap {
		if strings.Contains(lower, token) {
			s.dispatchMove(session, msg, dir)
			return
		}
	}

	if strings.Contains(lower, "帮助") || strings.Contains(lower, "help") {
		s.handleHelp(session)
		return
	}
	if strings.Contains(lower, "看") || strings.Contains(lower, "look") {
		s.handleLook(session)
		return
	}
	if strings.Contains(lower, "状态") || strings.Contains(lower, "status") || strings.Contains(lower, "属性") {
		s.handleStatus(session)
		return
	}
	if strings.Contains(lower, "背包") || strings.Contains(lower, "inventory") {
		s.handleInventory(session)
		return
	}
	if strings.Contains(lower, "任务") {
		s.handleQuestList(session)
		return
	}

	s.dispatchChat(session, msg, text, "room")
}

func (s *Server) inferIntentWithLLM(session *Session, text string) *inferredIntent {
	if s.llmClient == nil {
		observability.Info(s.sessionContext(session), "llm.intent.skipped", observability.Fields{
			"phase":      "llm_intent",
			"session_id": session.ID,
			"reason":     "llm_client_nil",
		})
		return nil
	}

	prompt := "你是MUD命令解析器，只返回JSON：{\"type\":\"...\",\"direction\":\"...\",\"content\":\"...\",\"target\":\"...\"}。" +
		"type 可选 move/look/help/status/inventory/quest_list/chat/npc_talk/quest_accept/combat_attack/unknown；" +
		"direction 仅 north/south/east/west/up/down 或空字符串；target 用于 npc_talk/quest_accept/combat_attack。" +
		"输入：" + text

	ctx, cancel := context.WithTimeout(context.Background(), s.llmTimeout)
	defer cancel()
	start := time.Now()

	out, err := s.llmClient.GenerateWithPrompt(ctx, prompt)
	if err != nil {
		observability.Error(s.sessionContext(session), "llm.intent.failed", err, observability.Fields{
			"phase":        "llm_intent",
			"session_id":   session.ID,
			"duration_ms":  time.Since(start).Milliseconds(),
			"input_length": len([]rune(text)),
		})
		return nil
	}

	content := strings.TrimSpace(out)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)

	var intent inferredIntent
	if err := json.Unmarshal([]byte(content), &intent); err != nil {
		observability.Error(s.sessionContext(session), "llm.intent.parse_failed", err, observability.Fields{
			"phase":       "llm_intent",
			"session_id":  session.ID,
			"duration_ms": time.Since(start).Milliseconds(),
			"raw_output":  content,
		})
		return nil
	}
	observability.Info(s.sessionContext(session), "llm.intent.success", observability.Fields{
		"phase":       "llm_intent",
		"session_id":  session.ID,
		"duration_ms": time.Since(start).Milliseconds(),
		"type":        intent.Type,
		"direction":   intent.Direction,
		"target":      intent.Target,
	})
	return &intent
}

func (s *Server) buildCombatNarrative(attacker, target *storage.Player, damage int, defeated bool) string {
	defaultNarrative := fmt.Sprintf("%s 对 %s 发起攻击，造成 %d 点伤害。", attacker.Name, target.Name, damage)

	if s.llmClient == nil {
		observability.Info(context.Background(), "llm.combat.skipped", observability.Fields{
			"phase":  "llm_combat",
			"reason": "llm_client_nil",
		})
		return defaultNarrative
	}

	worldCfg := s.engine.GetWorldConfig()
	if worldCfg == nil || !worldCfg.Game.LLM.Enabled {
		observability.Info(context.Background(), "llm.combat.skipped", observability.Fields{
			"phase":  "llm_combat",
			"reason": "world_llm_disabled",
		})
		return defaultNarrative
	}
	if enabled, exists := worldCfg.Game.LLM.Scenarios["combat_narrative"]; exists && !enabled {
		observability.Info(context.Background(), "llm.combat.skipped", observability.Fields{
			"phase":  "llm_combat",
			"reason": "scenario_disabled",
		})
		return defaultNarrative
	}

	defeatedText := "否"
	if defeated {
		defeatedText = "是"
	}

	prompt := fmt.Sprintf(
		"你是武侠小说文案师，请用金庸武侠风格写一条战斗播报。"+
			"要求：只输出一句中文，不要解释，不超过50字，突出招式与氛围。"+
			"攻击者：%s；防御者：%s；伤害：%d；目标是否被击败：%s。",
		attacker.Name, target.Name, damage, defeatedText,
	)

	ctx, cancel := context.WithTimeout(context.Background(), s.llmTimeout)
	defer cancel()
	start := time.Now()

	out, err := s.llmClient.GenerateWithPrompt(ctx, prompt)
	if err != nil {
		observability.Error(context.Background(), "llm.combat.failed", err, observability.Fields{
			"phase":       "llm_combat",
			"attacker_id": attacker.ID,
			"defender_id": target.ID,
			"duration_ms": time.Since(start).Milliseconds(),
		})
		return defaultNarrative
	}

	narrative := strings.TrimSpace(out)
	narrative = strings.Trim(narrative, "\"")
	narrative = strings.ReplaceAll(narrative, "\n", " ")
	narrative = strings.TrimSpace(narrative)
	if narrative == "" {
		observability.Info(context.Background(), "llm.combat.empty", observability.Fields{
			"phase":       "llm_combat",
			"attacker_id": attacker.ID,
			"defender_id": target.ID,
			"duration_ms": time.Since(start).Milliseconds(),
		})
		return defaultNarrative
	}

	rs := []rune(narrative)
	if len(rs) > 50 {
		narrative = string(rs[:50])
	}
	observability.Info(context.Background(), "llm.combat.success", observability.Fields{
		"phase":       "llm_combat",
		"attacker_id": attacker.ID,
		"defender_id": target.ID,
		"duration_ms": time.Since(start).Milliseconds(),
	})

	return narrative
}

func (s *Server) dispatchMove(session *Session, msg ClientMessage, direction string) {
	moveData, _ := json.Marshal(map[string]string{"direction": direction})
	s.handleMove(session, ClientMessage{
		Type:      "move",
		Timestamp: msg.Timestamp,
		TraceID:   msg.TraceID,
		RequestID: msg.RequestID,
		Data:      moveData,
	})
}

func (s *Server) dispatchChat(session *Session, msg ClientMessage, content, channel string) {
	chatData, _ := json.Marshal(map[string]string{
		"channel": channel,
		"content": content,
	})
	s.handleChat(session, ClientMessage{
		Type:      "chat",
		Timestamp: msg.Timestamp,
		TraceID:   msg.TraceID,
		RequestID: msg.RequestID,
		Data:      chatData,
	})
}

func (s *Server) dispatchNPCTalk(session *Session, msg ClientMessage, npc string) {
	payload, _ := json.Marshal(map[string]string{
		"npc": npc,
	})
	s.handleNPCTalk(session, ClientMessage{
		Type:      "npc_talk",
		Timestamp: msg.Timestamp,
		TraceID:   msg.TraceID,
		RequestID: msg.RequestID,
		Data:      payload,
	})
}

func (s *Server) dispatchQuestAccept(session *Session, msg ClientMessage, questID string) {
	payload, _ := json.Marshal(map[string]string{
		"quest_id": questID,
	})
	s.handleQuestAccept(session, ClientMessage{
		Type:      "quest_accept",
		Timestamp: msg.Timestamp,
		TraceID:   msg.TraceID,
		RequestID: msg.RequestID,
		Data:      payload,
	})
}

func (s *Server) dispatchCombatAttack(session *Session, msg ClientMessage, target string) {
	payload, _ := json.Marshal(map[string]string{
		"target": target,
	})
	s.handleCombatAttack(session, ClientMessage{
		Type:      "combat_attack",
		Timestamp: msg.Timestamp,
		TraceID:   msg.TraceID,
		RequestID: msg.RequestID,
		Data:      payload,
	})
}

func (s *Server) handleLook(session *Session) {
	playerRepo := s.engine.GetRepositories().Player
	player, err := playerRepo.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}
	s.sendRoomUpdate(session, player.LocationID)
}

func (s *Server) handleHelp(session *Session) {
	help := "可用指令：北/南/东/西, look, 状态, 背包, 任务, talk 村长, 攻击 张三, /logout, /q。也支持自然语言输入。"
	s.sendWorldEvent(session, "system", help)
}

func (s *Server) handleStatus(session *Session) {
	playerRepo := s.engine.GetRepositories().Player
	player, err := playerRepo.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}
	s.sendWorldEvent(session, "system", fmt.Sprintf("状态：Lv.%d HP %d/%d MP %d/%d 金币 %d", player.Level, player.HP, player.MaxHP, player.MP, player.MaxMP, player.Gold))
}

func (s *Server) handleInventory(session *Session) {
	s.sendWorldEvent(session, "system", "背包功能开发中，当前可先体验移动、聊天与观察。")
}

func (s *Server) handleQuestList(session *Session) {
	quests, err := s.engine.GetRepositories().Quest.GetActiveQuests(session.PlayerID)
	if err != nil || len(quests) == 0 {
		s.sendWorldEvent(session, "system", "当前没有进行中的任务。可与关键NPC对话触发任务。")
		return
	}

	items := make([]string, 0, len(quests))
	for _, q := range quests {
		items = append(items, fmt.Sprintf("%s(%s)", q.QuestID, q.CurrentStage))
	}
	s.sendWorldEvent(session, "system", "进行中的任务: "+strings.Join(items, "，"))
}

func (s *Server) handleCombatAttack(session *Session, msg ClientMessage) {
	var data struct {
		Target string `json:"target"`
	}
	if err := json.Unmarshal(msg.Data, &data); err != nil {
		s.sendError(session, "invalid_combat_attack", "Invalid combat attack data")
		return
	}

	targetName := strings.TrimSpace(data.Target)
	if targetName == "" {
		s.sendWorldEvent(session, "system", "请指定攻击目标。示例：攻击 张三")
		return
	}

	playerRepo := s.engine.GetRepositories().Player
	attacker, err := playerRepo.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}

	target, err := playerRepo.GetByName(targetName)
	if err != nil {
		s.sendWorldEvent(session, "system", "找不到该玩家。")
		return
	}

	if target.ID == attacker.ID {
		s.sendWorldEvent(session, "system", "你不能攻击自己。")
		return
	}

	if attacker.LocationID != target.LocationID {
		s.sendWorldEvent(session, "system", "目标不在附近。")
		return
	}

	s.playerMu.RLock()
	targetSession, ok := s.playerToConn[target.ID]
	s.playerMu.RUnlock()
	if !ok {
		s.sendWorldEvent(session, "system", "目标当前不在线。")
		return
	}

	base := attacker.Attack - target.Defense/2
	if base < 1 {
		base = 1
	}
	damage := base + s.rng.Intn(6) - 2
	if damage < 1 {
		damage = 1
	}

	target.HP -= damage
	defeated := false
	if target.HP <= 0 {
		target.HP = 0
		defeated = true
	}
	if err := playerRepo.Update(target); err != nil {
		s.sendError(session, "combat_update_failed", "Combat update failed")
		return
	}

	narrative := s.buildCombatNarrative(attacker, target, damage, defeated)
	s.sendCombatRound(session, target, damage, narrative)
	s.sendCombatRound(targetSession, target, damage, narrative)
	s.broadcastRoomChat(attacker.LocationID, "system", "战斗", narrative)

	if !defeated {
		return
	}

	respawn := s.engine.GetWorldConfig().Game.Respawn.Location
	if respawn == "" {
		respawn = "newbie_village"
	}
	oldLocation := target.LocationID
	target.HP = target.MaxHP
	target.MP = target.MaxMP
	target.LocationID = respawn
	if err := playerRepo.Update(target); err == nil {
		s.engine.GetWorldState().UpdatePlayerLocation(target.ID, respawn)
	}

	attacker.Exp += 10
	attacker.Gold += 5
	_ = playerRepo.Update(attacker)

	endNarrative := fmt.Sprintf("%s 击败了 %s，%s 被传送回重生点。", attacker.Name, target.Name, target.Name)
	s.sendCombatEnd(session, "victory", endNarrative)
	s.sendCombatEnd(targetSession, "defeat", endNarrative)
	s.sendRoomUpdate(session, attacker.LocationID)
	s.sendRoomUpdate(targetSession, respawn)
	s.broadcastRoomUpdate(oldLocation)
	s.broadcastRoomUpdate(respawn)
}

func (s *Server) handleNPCTalk(session *Session, msg ClientMessage) {
	var data struct {
		NPC   string `json:"npc"`
		Input string `json:"input"`
	}
	if err := json.Unmarshal(msg.Data, &data); err != nil {
		s.sendError(session, "invalid_npc_talk", "Invalid npc talk data")
		return
	}

	player, err := s.engine.GetRepositories().Player.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}
	world := s.engine.GetWorldConfig()
	location, ok := world.Locations[player.LocationID]
	if !ok {
		s.sendError(session, "location_not_found", "Location not found")
		return
	}

	target := strings.TrimSpace(data.NPC)
	if target == "" {
		s.sendWorldEvent(session, "system", "请指定要对话的NPC，例如：talk 村长")
		return
	}

	var npc *config.NPCConfig
	for _, npcID := range location.NPCs {
		n := world.NPCs[npcID]
		if npcID == target || n.Name == target {
			tmp := n
			npc = &tmp
			break
		}
	}
	if npc == nil {
		s.sendWorldEvent(session, "system", "附近没有这个NPC。")
		return
	}

	line := "……"
	if len(npc.Dialogue.Greetings) > 0 {
		line = npc.Dialogue.Greetings[0]
	}
	s.sendWorldEvent(session, "narrative", fmt.Sprintf("【%s】%s", npc.Name, line))

	if containsString(npc.Functions, "quest_giver") {
		s.tryTriggerTutorialQuest(session, npc)
	}
}

func (s *Server) handleQuestAccept(session *Session, msg ClientMessage) {
	var data struct {
		QuestID string `json:"quest_id"`
	}
	if err := json.Unmarshal(msg.Data, &data); err != nil {
		s.sendError(session, "invalid_quest_accept", "Invalid quest accept data")
		return
	}

	questID := strings.TrimSpace(data.QuestID)
	if questID == "" {
		s.sendWorldEvent(session, "system", "请指定任务ID。")
		return
	}

	worldQuest, ok := s.engine.GetWorldConfig().Quests[questID]
	if !ok {
		s.sendWorldEvent(session, "system", "找不到该任务。")
		return
	}

	qr := s.engine.GetRepositories().Quest
	if _, err := qr.GetPlayerQuests(session.PlayerID, questID); err == nil {
		s.sendWorldEvent(session, "system", "该任务已在进行中。")
		return
	}

	stageID := ""
	if len(worldQuest.Stages) > 0 {
		stageID = worldQuest.Stages[0].ID
	}
	pq := &storage.PlayerQuest{
		ID:           uuid.NewString(),
		PlayerID:     session.PlayerID,
		QuestID:      questID,
		Status:       "active",
		CurrentStage: stageID,
		Progress:     "{}",
		StartedAt:    time.Now(),
	}
	if err := qr.Create(pq); err != nil {
		s.sendError(session, "quest_accept_failed", "Failed to accept quest")
		return
	}

	s.sendQuestUpdate(session, questID, stageID, "任务已接受")
}

func (s *Server) tryTriggerTutorialQuest(session *Session, npc *config.NPCConfig) {
	const questID = "tutorial"
	worldQuest, ok := s.engine.GetWorldConfig().Quests[questID]
	if !ok {
		return
	}

	qr := s.engine.GetRepositories().Quest
	current, err := qr.GetPlayerQuests(session.PlayerID, questID)
	if err != nil {
		if err != gorm.ErrRecordNotFound {
			return
		}

		stageID := ""
		if len(worldQuest.Stages) > 0 {
			stageID = worldQuest.Stages[0].ID
		}
		pq := &storage.PlayerQuest{
			ID:           uuid.NewString(),
			PlayerID:     session.PlayerID,
			QuestID:      questID,
			Status:       "active",
			CurrentStage: stageID,
			Progress:     "{}",
			StartedAt:    time.Now(),
		}
		if err := qr.Create(pq); err == nil {
			s.sendWorldEvent(session, "system", fmt.Sprintf("触发任务【%s】", worldQuest.Name))
			s.sendQuestUpdate(session, questID, stageID, "任务已触发")
		}
		return
	}

	if current.Status != "active" {
		return
	}

	stageIdx := -1
	for i, st := range worldQuest.Stages {
		if st.ID == current.CurrentStage {
			stageIdx = i
			break
		}
	}
	if stageIdx < 0 {
		return
	}

	stage := worldQuest.Stages[stageIdx]
	if stage.Type != "talk" {
		return
	}

	for _, cond := range stage.Conditions {
		if cond.Type == "npc_dialogue" && cond.NPCID == npc.ID {
			next := stage.NextStage
			if next == "" {
				now := time.Now()
				current.Status = "completed"
				current.CompletedAt = &now
				_ = qr.Update(current)
				s.sendQuestUpdate(session, questID, "", "任务已完成")
				return
			}

			current.CurrentStage = next
			_ = qr.Update(current)
			s.sendQuestUpdate(session, questID, next, "任务阶段已推进")
			return
		}
	}
}

func (s *Server) sendQuestUpdate(session *Session, questID, stage, message string) {
	msg := Message{
		Type:      "quest_update",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data: map[string]interface{}{
			"quest_id":      questID,
			"current_stage": stage,
			"message":       message,
			"narrative":     fmt.Sprintf("任务[%s]：%s", questID, message),
		},
	}
	s.sendMessage(session, msg)
}

func (s *Server) getLocationExits(locationID string) map[string]locationExit {
	worldCfg := s.engine.GetWorldConfig()
	locCfg, ok := worldCfg.Locations[locationID]
	if !ok {
		return map[string]locationExit{}
	}

	exits := make(map[string]locationExit)
	for dir, exit := range locCfg.Exits {
		exits[strings.ToLower(dir)] = locationExit{
			Target:      exit.Target,
			Description: exit.Description,
		}
	}

	// Add implicit reverse exits so players can usually return even if config misses one side.
	for srcID, srcLoc := range worldCfg.Locations {
		for dir, ex := range srcLoc.Exits {
			if ex.Target != locationID {
				continue
			}
			rev := reverseDirection(strings.ToLower(dir))
			if rev == "" {
				continue
			}
			if _, exists := exits[rev]; exists {
				continue
			}
			exits[rev] = locationExit{
				Target:      srcID,
				Description: "沿原路返回",
			}
		}
	}
	return exits
}

func (s *Server) buildRoomData(locationID string) map[string]interface{} {
	worldCfg := s.engine.GetWorldConfig()
	locCfg, ok := worldCfg.Locations[locationID]
	if !ok {
		return map[string]interface{}{
			"id":          locationID,
			"name":        locationID,
			"description": "",
			"npcs":        []interface{}{},
			"players":     []interface{}{},
			"exits":       []interface{}{},
		}
	}

	npcs := make([]map[string]interface{}, 0, len(locCfg.NPCs))
	for _, npcID := range locCfg.NPCs {
		name := npcID
		if npcCfg, exists := worldCfg.NPCs[npcID]; exists {
			name = npcCfg.Name
		}
		npcs = append(npcs, map[string]interface{}{
			"id":   npcID,
			"name": name,
		})
	}

	exitMap := s.getLocationExits(locationID)
	exitKeys := make([]string, 0, len(exitMap))
	for dir := range exitMap {
		exitKeys = append(exitKeys, dir)
	}
	sort.Strings(exitKeys)
	exits := make([]map[string]interface{}, 0, len(exitKeys))
	for _, dir := range exitKeys {
		ex := exitMap[strings.ToLower(dir)]
		exits = append(exits, map[string]interface{}{
			"direction": strings.ToLower(dir),
			"name":      dir,
			"target":    ex.Target,
		})
	}

	onlinePlayers, _ := s.engine.GetRepositories().Player.GetPlayersAtLocation(locationID)
	players := make([]map[string]interface{}, 0, len(onlinePlayers))
	for _, p := range onlinePlayers {
		players = append(players, map[string]interface{}{
			"id":          p.ID,
			"name":        p.Name,
			"level":       p.Level,
			"hp":          p.HP,
			"max_hp":      p.MaxHP,
			"mp":          p.MP,
			"max_mp":      p.MaxMP,
			"exp":         p.Exp,
			"location_id": p.LocationID,
			"gold":        p.Gold,
		})
	}

	return map[string]interface{}{
		"id":          locCfg.ID,
		"name":        locCfg.Name,
		"description": strings.TrimSpace(locCfg.Description),
		"npcs":        npcs,
		"players":     players,
		"exits":       exits,
	}
}

func (s *Server) sendAuthOK(session *Session, player *storage.Player) {
	message := Message{
		Type:      "auth_ok",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data: map[string]interface{}{
			"player_id": session.PlayerID,
			"player": map[string]interface{}{
				"id":          player.ID,
				"name":        player.Name,
				"level":       player.Level,
				"hp":          player.HP,
				"max_hp":      player.MaxHP,
				"mp":          player.MP,
				"max_mp":      player.MaxMP,
				"exp":         player.Exp,
				"location_id": player.LocationID,
				"gold":        player.Gold,
			},
		},
	}
	s.sendMessage(session, message)
}

func (s *Server) sendOnboarding(session *Session, player *storage.Player) {
	s.sendWorldEvent(session, "system", fmt.Sprintf("欢迎，%s。你已踏入江湖。输入“帮助”查看指令。", player.Name))
	s.sendWorldEvent(session, "narrative", "【村长】笑着向你点头：先看看四周（look），再试着向东行。可输入 talk 村长 互动。")
}

func (s *Server) sendAuthFailed(session *Session, reason string) {
	message := Message{
		Type:      "auth_failed",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data: map[string]interface{}{
			"error":   reason,
			"message": "认证失败，请重新登录",
		},
	}
	s.sendMessage(session, message)
}

func (s *Server) sendError(session *Session, code, message string) {
	msg := Message{
		Type:      "error",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data: map[string]interface{}{
			"code":    code,
			"message": message,
		},
	}
	s.sendMessage(session, msg)
}

func (s *Server) sendPong(session *Session) {
	msg := Message{
		Type:      "pong",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data: map[string]interface{}{
			"server_time": time.Now().Unix(),
		},
	}
	s.sendMessage(session, msg)
}

func (s *Server) sendChatMessage(session *Session, channel, senderID, senderName, content string) {
	msg := Message{
		Type:      "chat",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data: map[string]interface{}{
			"id":      uuid.NewString(),
			"channel": channel,
			"sender": map[string]interface{}{
				"id":   senderID,
				"name": senderName,
			},
			"content": content,
		},
	}
	s.sendMessage(session, msg)
}

func (s *Server) sendRoomUpdate(session *Session, locationID string) {
	msg := Message{
		Type:      "room_update",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data:      s.buildRoomData(locationID),
	}
	s.sendMessage(session, msg)
	s.maybeSendProactiveNPCHint(session, locationID)
}

func (s *Server) sendWorldEvent(session *Session, eventType, content string) {
	msg := Message{
		Type:      "world_event",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data: map[string]interface{}{
			"id":      uuid.NewString(),
			"type":    eventType,
			"content": content,
		},
	}
	s.sendMessage(session, msg)
}

func (s *Server) sendCombatRound(session *Session, target *storage.Player, damage int, narrative string) {
	msg := Message{
		Type:      "combat_round",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data: map[string]interface{}{
			"target": map[string]interface{}{
				"id":     target.ID,
				"name":   target.Name,
				"hp":     target.HP,
				"max_hp": target.MaxHP,
			},
			"damage":    damage,
			"narrative": narrative,
		},
	}
	s.sendMessage(session, msg)
}

func (s *Server) sendCombatEnd(session *Session, result, narrative string) {
	msg := Message{
		Type:      "combat_end",
		Timestamp: time.Now().Unix(),
		TraceID:   session.TraceID,
		RequestID: session.RequestID,
		Data: map[string]interface{}{
			"result":    result,
			"narrative": narrative,
		},
	}
	s.sendMessage(session, msg)
}

func (s *Server) sendMessage(session *Session, message Message) {
	if message.TraceID == "" {
		message.TraceID = session.TraceID
	}
	if message.RequestID == "" {
		message.RequestID = session.RequestID
	}

	data, err := json.Marshal(message)
	if err != nil {
		observability.Error(s.sessionContext(session), "ws.message.marshal_failed", err, observability.Fields{
			"phase":      "ws_message",
			"session_id": session.ID,
			"player_id":  session.PlayerID,
		})
		return
	}

	select {
	case session.Send <- data:
	default:
	}
}

func (s *Server) unregisterSession(session *Session) {
	session.closeOnce.Do(func() {
		locationID := ""
		if session.PlayerID != "" {
			if p, err := s.engine.GetRepositories().Player.GetByID(session.PlayerID); err == nil {
				locationID = p.LocationID
			}
		}

		s.sessionsMu.Lock()
		delete(s.sessions, session.ID)
		s.sessionsMu.Unlock()

		s.playerMu.Lock()
		delete(s.playerToConn, session.PlayerID)
		s.playerMu.Unlock()

		if session.PlayerID != "" {
			playerRepo := s.engine.GetRepositories().Player
			_ = playerRepo.UpdateStatus(session.PlayerID, "offline")
			s.engine.GetWorldState().RemovePlayer(session.PlayerID)
		}

		if locationID != "" {
			s.broadcastRoomUpdate(locationID)
		}
		s.broadcastOnlineCount()

		close(session.Send)
		_ = session.Conn.Close()
	})
}

func (s *Server) sessionContext(session *Session) context.Context {
	return observability.WithTraceAndRequest(context.Background(), session.TraceID, session.RequestID)
}

func (s *Server) sendPrivateChat(session *Session, targetName, senderID, senderName, content string) {
	targetPlayer, err := s.engine.GetRepositories().Player.GetByName(targetName)
	if err != nil {
		s.sendWorldEvent(session, "system", "找不到该玩家。")
		return
	}

	s.playerMu.RLock()
	targetSession, ok := s.playerToConn[targetPlayer.ID]
	s.playerMu.RUnlock()
	if !ok {
		s.sendWorldEvent(session, "system", "对方当前不在线。")
		return
	}

	s.sendChatMessage(targetSession, "private", senderID, senderName, content)
	s.sendChatMessage(session, "private", senderID, senderName, content)
}

func (s *Server) roomSessions(locationID string) []*Session {
	players, err := s.engine.GetRepositories().Player.GetPlayersAtLocation(locationID)
	if err != nil {
		return nil
	}

	playerIDs := make(map[string]struct{}, len(players))
	for _, p := range players {
		playerIDs[p.ID] = struct{}{}
	}

	s.playerMu.RLock()
	defer s.playerMu.RUnlock()
	out := make([]*Session, 0, len(players))
	for playerID, sess := range s.playerToConn {
		if _, ok := playerIDs[playerID]; ok {
			out = append(out, sess)
		}
	}
	return out
}

func (s *Server) broadcastRoomChat(locationID, senderID, senderName, content string) {
	for _, sess := range s.roomSessions(locationID) {
		s.sendChatMessage(sess, "room", senderID, senderName, content)
	}
}

func (s *Server) broadcastRoomUpdate(locationID string) {
	for _, sess := range s.roomSessions(locationID) {
		s.sendRoomUpdate(sess, locationID)
	}
}

func (s *Server) broadcastOnlineCount() {
	onlinePlayers, err := s.engine.GetRepositories().Player.GetOnlinePlayers()
	if err != nil {
		return
	}
	count := len(onlinePlayers)

	s.sessionsMu.RLock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.sessionsMu.RUnlock()

	for _, sess := range sessions {
		msg := Message{
			Type:      "online_update",
			Timestamp: time.Now().Unix(),
			TraceID:   sess.TraceID,
			RequestID: sess.RequestID,
			Data: map[string]interface{}{
				"count": count,
			},
		}
		s.sendMessage(sess, msg)
	}
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func reverseDirection(dir string) string {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "north":
		return "south"
	case "south":
		return "north"
	case "east":
		return "west"
	case "west":
		return "east"
	case "up":
		return "down"
	case "down":
		return "up"
	default:
		return ""
	}
}

func (s *Server) pushTrail(session *Session, locationID string) {
	if locationID == "" {
		return
	}
	session.stateMu.Lock()
	defer session.stateMu.Unlock()
	if n := len(session.trail); n > 0 && session.trail[n-1] == locationID {
		return
	}
	session.trail = append(session.trail, locationID)
	if len(session.trail) > 16 {
		session.trail = append([]string{}, session.trail[len(session.trail)-16:]...)
	}
}

func (s *Server) popTrail(session *Session) string {
	session.stateMu.Lock()
	defer session.stateMu.Unlock()
	n := len(session.trail)
	if n == 0 {
		return ""
	}
	last := session.trail[n-1]
	session.trail = session.trail[:n-1]
	return last
}

func (s *Server) movePlayerTo(session *Session, targetLocation, narrative string) {
	if targetLocation == "" {
		return
	}
	playerRepo := s.engine.GetRepositories().Player
	player, err := playerRepo.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}

	oldLocation := player.LocationID
	if oldLocation == targetLocation {
		if narrative != "" {
			s.sendWorldEvent(session, "narrative", narrative)
		}
		return
	}

	if err := playerRepo.UpdateLocation(session.PlayerID, targetLocation); err != nil {
		s.sendError(session, "move_failed", "Move failed")
		return
	}
	s.engine.GetWorldState().UpdatePlayerLocation(session.PlayerID, targetLocation)

	s.sendRoomUpdate(session, targetLocation)
	s.broadcastRoomUpdate(oldLocation)
	s.broadcastRoomUpdate(targetLocation)
	if narrative != "" {
		s.sendWorldEvent(session, "narrative", narrative)
	}
}

func (s *Server) handleReturnPrevious(session *Session) {
	prev := s.popTrail(session)
	if prev == "" {
		s.sendWorldEvent(session, "system", "你还没有可返回的路径记录。可以输入“回城”先回安全点。")
		return
	}
	s.movePlayerTo(session, prev, "你沿着记忆中的路线折返。")
}

func (s *Server) handleRecall(session *Session) {
	respawn := s.engine.GetWorldConfig().Game.Respawn.Location
	if respawn == "" {
		respawn = "newbie_village"
	}
	s.movePlayerTo(session, respawn, "你默念口诀，化作一道轻烟回到安全地带。")
}

func (s *Server) maybeSendProactiveNPCHint(session *Session, locationID string) {
	world := s.engine.GetWorldConfig()
	loc, ok := world.Locations[locationID]
	if !ok || len(loc.NPCs) == 0 {
		return
	}

	session.stateMu.Lock()
	now := time.Now()
	if session.lastHintLoc == locationID && now.Sub(session.lastHintAt) < 20*time.Second {
		session.stateMu.Unlock()
		return
	}
	session.lastHintLoc = locationID
	session.lastHintAt = now
	session.stateMu.Unlock()

	npcID := loc.NPCs[s.rng.Intn(len(loc.NPCs))]
	npcCfg, exists := world.NPCs[npcID]
	if !exists {
		return
	}

	line := ""
	if len(npcCfg.Dialogue.Greetings) > 0 {
		line = npcCfg.Dialogue.Greetings[s.rng.Intn(len(npcCfg.Dialogue.Greetings))]
	} else {
		line = "初来乍到？有事尽可问我。"
	}
	s.sendWorldEvent(session, "narrative", fmt.Sprintf("【%s】主动招呼你：%s", npcCfg.Name, line))

	if containsString(npcCfg.Functions, "quest_giver") {
		quests, err := s.engine.GetRepositories().Quest.GetActiveQuests(session.PlayerID)
		if err == nil && len(quests) == 0 {
			s.sendWorldEvent(session, "system", fmt.Sprintf("%s似乎有任务给你，可尝试输入“talk %s”。", npcCfg.Name, npcCfg.Name))
		}
	}
}

func isReturnIntent(text string) bool {
	t := strings.TrimSpace(strings.ToLower(text))
	switch t {
	case "back", "返回", "回去", "后退", "退回", "原路返回":
		return true
	}
	return strings.Contains(t, "回到刚才") || strings.Contains(t, "回上一")
}

func isRecallIntent(text string) bool {
	t := strings.TrimSpace(strings.ToLower(text))
	switch t {
	case "recall", "home", "回城", "回村", "回安全点", "传送回城", "回新手村":
		return true
	}
	return strings.Contains(t, "送我回城") || strings.Contains(t, "我要回村")
}

func parseNPCFromInput(text string) string {
	t := strings.TrimSpace(text)
	l := strings.ToLower(t)
	if strings.HasPrefix(l, "talk ") {
		return strings.TrimSpace(t[5:])
	}
	if strings.HasPrefix(t, "对话 ") {
		return strings.TrimSpace(strings.TrimPrefix(t, "对话 "))
	}
	if strings.HasPrefix(t, "和") && strings.Contains(t, "说") {
		body := strings.TrimPrefix(t, "和")
		parts := strings.SplitN(body, "说", 2)
		if len(parts) > 0 {
			return strings.TrimSpace(parts[0])
		}
	}
	return ""
}

func parseQuestFromInput(text string) string {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "接任务 ") {
		return strings.TrimSpace(strings.TrimPrefix(t, "接任务 "))
	}
	if strings.HasPrefix(t, "接受任务 ") {
		return strings.TrimSpace(strings.TrimPrefix(t, "接受任务 "))
	}
	return ""
}

func parseCombatTarget(text string) string {
	t := strings.TrimSpace(text)
	l := strings.ToLower(t)
	if strings.HasPrefix(l, "attack ") {
		return strings.TrimSpace(t[7:])
	}
	if strings.HasPrefix(t, "攻击 ") {
		return strings.TrimSpace(strings.TrimPrefix(t, "攻击 "))
	}
	if strings.HasPrefix(t, "打 ") {
		return strings.TrimSpace(strings.TrimPrefix(t, "打 "))
	}
	return ""
}
