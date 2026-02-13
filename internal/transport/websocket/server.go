package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
	case "faction_info":
		s.handleFactionInfo(session)
	case "npc_talk":
		s.handleNPCTalk(session, msg)
	case "quest_accept":
		s.handleQuestAccept(session, msg)
	case "combat_attack":
		s.handleCombatAttack(session, msg)
	case "guild_create":
		s.handleGuildCreate(session, msg)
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
		available := make([]string, 0, len(exits))
		for dir := range exits {
			available = append(available, dir)
		}
		sort.Strings(available)
		if len(available) == 0 {
			s.sendWorldEvent(session, "system", "这个地点没有可用出口。")
		} else {
			s.sendWorldEvent(session, "system", "这个方向没有路。可走方向："+strings.Join(available, "、"))
		}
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
	s.advanceQuestsOnMove(session, exit.Target)
	s.failQuestsOnEvent(session, "move", map[string]string{"location_id": exit.Target})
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
	if talk := parseTalkInput(text); talk.Target != "" {
		s.dispatchNPCTalk(session, msg, talk.Target, talk.Input)
		return
	}

	if questID := parseQuestFromInput(text); questID != "" {
		s.dispatchQuestAccept(session, msg, questID)
		return
	}
	if parseFactionInfoFromInput(text) {
		s.handleFactionInfo(session)
		return
	}
	if guildName := parseGuildCreateFromInput(text); guildName != "" {
		s.dispatchGuildCreate(session, msg, guildName)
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
		case "faction_info":
			s.handleFactionInfo(session)
			return
		case "chat":
			if strings.TrimSpace(inferred.Content) != "" {
				s.dispatchChat(session, msg, inferred.Content, "room")
				return
			}
		case "npc_talk":
			if strings.TrimSpace(inferred.Target) != "" {
				s.dispatchNPCTalk(session, msg, inferred.Target, inferred.Content)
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
		case "guild_create":
			if strings.TrimSpace(inferred.Target) != "" {
				s.dispatchGuildCreate(session, msg, inferred.Target)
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
		"type 可选 move/look/help/status/inventory/quest_list/faction_info/chat/npc_talk/quest_accept/combat_attack/guild_create/unknown；" +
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

func (s *Server) dispatchNPCTalk(session *Session, msg ClientMessage, npc, input string) {
	payload, _ := json.Marshal(map[string]string{
		"npc":   npc,
		"input": strings.TrimSpace(input),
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

func (s *Server) dispatchGuildCreate(session *Session, msg ClientMessage, name string) {
	payload, _ := json.Marshal(map[string]string{
		"name": strings.TrimSpace(name),
	})
	s.handleGuildCreate(session, ClientMessage{
		Type:      "guild_create",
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
	help := "可用指令：北/南/东/西, look, 状态, 背包, 任务, 门派, talk 村长, talk 张三 你好, 攻击 张三, 创建帮派 帮名, /logout, /q。也支持自然语言输入。"
	s.sendWorldEvent(session, "system", help)
	s.sendWorldEvent(session, "system", "快捷示例："+s.buildInputHint(session))
}

func (s *Server) handleStatus(session *Session) {
	playerRepo := s.engine.GetRepositories().Player
	player, err := playerRepo.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}
	factionName := "无门派"
	if fc, ok := s.engine.GetWorldConfig().Factions[player.FactionID]; ok && strings.TrimSpace(fc.Name) != "" {
		factionName = fc.Name
	}
	guildStatus := "无帮派"
	if player.GuildID != "" {
		if g, e := s.engine.GetRepositories().Guild.GetByID(player.GuildID); e == nil {
			guildStatus = g.Name
		}
	}
	s.sendWorldEvent(session, "system", fmt.Sprintf("状态：Lv.%d HP %d/%d MP %d/%d 金币 %d 门派[%s] 帮派[%s]", player.Level, player.HP, player.MaxHP, player.MP, player.MaxMP, player.Gold, factionName, guildStatus))
}

func (s *Server) handleInventory(session *Session) {
	s.sendWorldEvent(session, "system", "背包功能开发中，当前可先体验移动、聊天与观察。")
}

func (s *Server) handleQuestList(session *Session) {
	s.expireTimedOutQuests(session)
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

func (s *Server) handleFactionInfo(session *Session) {
	player, err := s.engine.GetRepositories().Player.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}
	world := s.engine.GetWorldConfig()
	lines := make([]string, 0, len(world.Factions))
	for _, f := range world.Factions {
		line := fmt.Sprintf("%s(入门等级%d，总坛:%s)", f.Name, f.Requirements.MinLevel, f.Headquarters)
		lines = append(lines, line)
	}
	sort.Strings(lines)
	if len(lines) == 0 {
		s.sendWorldEvent(session, "system", "当前世界未配置门派信息。")
		return
	}
	s.sendWorldEvent(session, "system", "可选门派："+strings.Join(lines, "；"))
	if f, ok := world.Factions[player.FactionID]; ok {
		s.sendWorldEvent(session, "system", fmt.Sprintf("你当前所属门派：%s。描述：%s", f.Name, f.Description))
	}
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
		if s.handleMobAttack(session, attacker, targetName) {
			return
		}
		s.sendWorldEvent(session, "system", "找不到该玩家或可战斗目标。")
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
	worldCfg := s.engine.GetWorldConfig()
	if !worldCfg.Game.PK.Enabled {
		s.sendWorldEvent(session, "system", "当前服务器已关闭玩家间切磋。")
		return
	}
	if isSafeZone(worldCfg, attacker.LocationID) {
		s.sendWorldEvent(session, "system", "安全区内禁止战斗。")
		return
	}
	if worldCfg.Game.PK.LevelDiffLimit > 0 {
		diff := attacker.Level - target.Level
		if diff < 0 {
			diff = -diff
		}
		if diff > worldCfg.Game.PK.LevelDiffLimit {
			s.sendWorldEvent(session, "system", fmt.Sprintf("双方等级差超过%d，无法切磋。", worldCfg.Game.PK.LevelDiffLimit))
			return
		}
	}

	s.playerMu.RLock()
	targetSession, ok := s.playerToConn[target.ID]
	s.playerMu.RUnlock()
	if !ok {
		s.sendWorldEvent(session, "system", "目标当前不在线。")
		return
	}

	base := computeBaseDamage(worldCfg.Game.Combat.DamageFormula.Base, attacker, target)
	if base < 1 {
		base = 1
	}
	damage := applyDamageVariance(base, worldCfg.Game.Combat.DamageFormula.Variance, s.rng)
	damage = applyCrit(damage, worldCfg.Game.Combat.DamageFormula.CritChance, worldCfg.Game.Combat.DamageFormula.CritMultiplier, s.rng)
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

	respawn := worldCfg.Game.Respawn.Location
	if respawn == "" {
		respawn = "newbie_village"
	}
	oldLocation := target.LocationID
	target.HP = int(math.Max(1, float64(target.MaxHP)*worldCfg.Game.Respawn.HPPercent))
	target.MP = int(math.Max(1, float64(target.MaxMP)*worldCfg.Game.Respawn.MPPercent))
	target.LocationID = respawn
	if err := playerRepo.Update(target); err == nil {
		s.engine.GetWorldState().UpdatePlayerLocation(target.ID, respawn)
	}

	gainedExp := evaluateRewardFormula(worldCfg.Game.Combat.Rewards.ExpFormula, target.Level, 10)
	s.applyExpGain(attacker, gainedExp)
	attacker.Gold += evaluateRewardFormula(worldCfg.Game.Combat.Rewards.GoldFormula, target.Level, 2)
	_ = playerRepo.Update(attacker)

	endNarrative := fmt.Sprintf("%s 击败了 %s，%s 被传送回重生点。", attacker.Name, target.Name, target.Name)
	s.sendCombatEnd(session, "victory", endNarrative)
	s.sendCombatEnd(targetSession, "defeat", endNarrative)
	s.sendRoomUpdate(session, attacker.LocationID)
	s.sendRoomUpdate(targetSession, respawn)
	s.broadcastRoomUpdate(oldLocation)
	s.broadcastRoomUpdate(respawn)
	s.advanceQuestsOnCombatWin(session, target.ID, target.Name)
	s.failQuestsOnEvent(targetSession, "death", map[string]string{
		"target_id":   target.ID,
		"target_name": target.Name,
		"killer_id":   attacker.ID,
	})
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
	input := strings.TrimSpace(data.Input)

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
		var targetPlayer *storage.Player
		playersAtLoc, _ := s.engine.GetRepositories().Player.GetPlayersAtLocation(player.LocationID)
		for i := range playersAtLoc {
			p := playersAtLoc[i]
			if p.ID == player.ID {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(p.Name), target) || strings.EqualFold(strings.TrimSpace(p.ID), target) {
				tmp := p
				targetPlayer = &tmp
				break
			}
		}
		if targetPlayer != nil {
			s.playerMu.RLock()
			targetSession, online := s.playerToConn[targetPlayer.ID]
			s.playerMu.RUnlock()
			if !online {
				s.sendWorldEvent(session, "system", "对方当前不在线。")
				return
			}
			content := input
			if content == "" {
				content = "……"
			}
			s.sendWorldEvent(session, "narrative", fmt.Sprintf("你对%s说道：%s", targetPlayer.Name, content))
			s.sendWorldEvent(targetSession, "narrative", fmt.Sprintf("%s对你说道：%s", player.Name, content))
			return
		}

		names := make([]string, 0, len(location.NPCs)+4)
		for _, npcID := range location.NPCs {
			if cfg, ok := world.NPCs[npcID]; ok && strings.TrimSpace(cfg.Name) != "" {
				names = append(names, cfg.Name)
			}
		}
		playersAtLoc, _ = s.engine.GetRepositories().Player.GetPlayersAtLocation(player.LocationID)
		for i := range playersAtLoc {
			p := playersAtLoc[i]
			if p.ID == player.ID {
				continue
			}
			if strings.TrimSpace(p.Name) != "" {
				names = append(names, p.Name)
			}
		}
		sort.Strings(names)
		if len(names) == 0 {
			s.sendWorldEvent(session, "system", "附近没有这个对话对象。")
		} else {
			s.sendWorldEvent(session, "system", "附近没有这个对话对象。可对话对象："+strings.Join(names, "、"))
		}
		return
	}

	line := "……"
	if input != "" && len(npc.Dialogue.Topics) > 0 {
		for topic, lines := range npc.Dialogue.Topics {
			if strings.Contains(input, topic) && len(lines) > 0 {
				line = lines[s.rng.Intn(len(lines))]
				break
			}
		}
	}
	if line == "……" && len(npc.Dialogue.Greetings) > 0 {
		line = npc.Dialogue.Greetings[s.rng.Intn(len(npc.Dialogue.Greetings))]
	}
	s.sendWorldEvent(session, "narrative", fmt.Sprintf("【%s】%s", npc.Name, line))

	if containsString(npc.Functions, "heal") && (strings.Contains(input, "治疗") || strings.Contains(strings.ToLower(input), "heal")) {
		playerRepo := s.engine.GetRepositories().Player
		player, err := playerRepo.GetByID(session.PlayerID)
		if err == nil {
			player.HP = player.MaxHP
			player.MP = player.MaxMP
			_ = playerRepo.Update(player)
			s.sendWorldEvent(session, "system", fmt.Sprintf("【%s】已为你调息疗伤，气血与内力恢复。", npc.Name))
		}
	}
	if containsString(npc.Functions, "shop") && (strings.Contains(input, "商店") || strings.Contains(input, "买") || strings.Contains(strings.ToLower(input), "shop")) {
		if npc.Shop == nil || len(npc.Shop.Items) == 0 {
			s.sendWorldEvent(session, "system", "这位商人暂时没有货物。")
		} else {
			items := make([]string, 0, len(npc.Shop.Items))
			for _, si := range npc.Shop.Items {
				itemName := si.ID
				if cfg, ok := s.engine.GetWorldConfig().Items[si.ID]; ok && strings.TrimSpace(cfg.Name) != "" {
					itemName = cfg.Name
				}
				items = append(items, fmt.Sprintf("%s(%d金, 库存%d)", itemName, si.Price, si.Stock))
			}
			s.sendWorldEvent(session, "system", "可购买商品："+strings.Join(items, "，"))
		}
	}

	if containsString(npc.Functions, "quest_giver") {
		s.tryTriggerTutorialQuest(session, npc)
	}
	s.advanceQuestsOnNPCDialogue(session, npc.ID)
	s.failQuestsOnEvent(session, "npc_dialogue", map[string]string{"npc_id": npc.ID})
}

func (s *Server) handleGuildCreate(session *Session, msg ClientMessage) {
	var data struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(msg.Data, &data); err != nil {
		s.sendError(session, "invalid_guild_create", "Invalid guild create data")
		return
	}
	guildName := strings.TrimSpace(data.Name)
	if guildName == "" {
		s.sendWorldEvent(session, "system", "请提供帮派名称，例如：创建帮派 龙门")
		return
	}

	worldCfg := s.engine.GetWorldConfig()
	if !worldCfg.Game.Guild.Enabled {
		s.sendWorldEvent(session, "system", "当前服务器未开启帮派系统。")
		return
	}
	if utf8.RuneCountInString(guildName) > worldCfg.Game.Guild.MaxNameLength {
		s.sendWorldEvent(session, "system", fmt.Sprintf("帮派名称不能超过%d个字符。", worldCfg.Game.Guild.MaxNameLength))
		return
	}

	playerRepo := s.engine.GetRepositories().Player
	player, err := playerRepo.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}
	if player.GuildID != "" {
		s.sendWorldEvent(session, "system", "你已加入帮派，无法重复创建。")
		return
	}
	if player.Level < worldCfg.Game.Guild.CreateLevel {
		s.sendWorldEvent(session, "system", fmt.Sprintf("创建帮派需要达到%d级。", worldCfg.Game.Guild.CreateLevel))
		return
	}
	if player.Gold < worldCfg.Game.Guild.CreateCost {
		s.sendWorldEvent(session, "system", fmt.Sprintf("创建帮派需要%d金币。", worldCfg.Game.Guild.CreateCost))
		return
	}

	guildRepo := s.engine.GetRepositories().Guild
	if _, err := guildRepo.GetByName(guildName); err == nil {
		s.sendWorldEvent(session, "system", "该帮派名称已存在。")
		return
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		s.sendError(session, "guild_lookup_failed", "Guild lookup failed")
		return
	}

	guild := &storage.Guild{
		ID:         uuid.NewString(),
		Name:       guildName,
		LeaderID:   player.ID,
		MaxMembers: worldCfg.Game.Guild.MaxMembers,
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
	}
	if err := guildRepo.Create(guild); err != nil {
		s.sendError(session, "guild_create_failed", "Guild create failed")
		return
	}
	if err := guildRepo.AddMember(guild.ID, player.ID, "leader"); err != nil {
		s.sendError(session, "guild_member_add_failed", "Guild member add failed")
		return
	}

	player.Gold -= worldCfg.Game.Guild.CreateCost
	player.GuildID = guild.ID
	if err := playerRepo.Update(player); err != nil {
		s.sendError(session, "guild_player_update_failed", "Guild player update failed")
		return
	}

	s.sendWorldEvent(session, "system", fmt.Sprintf("恭喜！你成功创建帮派【%s】。", guildName))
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

	player, err := s.engine.GetRepositories().Player.GetByID(session.PlayerID)
	if err != nil {
		s.sendError(session, "player_not_found", "Player not found")
		return
	}

	qr := s.engine.GetRepositories().Quest
	if existing, err := qr.GetPlayerQuests(session.PlayerID, questID); err == nil {
		if existing.Status == "active" {
			s.sendWorldEvent(session, "system", "该任务已在进行中。")
			return
		}
		if existing.Status == "completed" && !worldQuest.Repeatable {
			s.sendWorldEvent(session, "system", "该任务不可重复接取。")
			return
		}
		if existing.Status == "completed" && worldQuest.Repeatable {
			existing.Status = "active"
			existing.CurrentStage = ""
			if len(worldQuest.Stages) > 0 {
				existing.CurrentStage = worldQuest.Stages[0].ID
			}
			existing.StartedAt = time.Now()
			existing.CompletedAt = nil
			existing.Progress = "{}"
			if err := qr.Update(existing); err != nil {
				s.sendError(session, "quest_accept_failed", "Failed to accept quest")
				return
			}
			s.sendQuestUpdate(session, questID, existing.CurrentStage, "任务已重新接受")
			return
		}
	}

	if ok, reason := s.checkQuestPrerequisites(player, worldQuest); !ok {
		s.sendWorldEvent(session, "system", reason)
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
	_ = npc
	worldQuest, ok := s.engine.GetWorldConfig().Quests[questID]
	if !ok {
		return
	}
	player, err := s.engine.GetRepositories().Player.GetByID(session.PlayerID)
	if err != nil {
		return
	}

	qr := s.engine.GetRepositories().Quest
	current, err := qr.GetPlayerQuests(session.PlayerID, questID)
	if err != nil {
		if err != gorm.ErrRecordNotFound {
			return
		}
		if ok, _ := s.checkQuestPrerequisites(player, worldQuest); !ok {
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
	}
	_ = current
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

func (s *Server) handleMobAttack(session *Session, attacker *storage.Player, targetName string) bool {
	world := s.engine.GetWorldConfig()
	loc, ok := world.Locations[attacker.LocationID]
	if !ok || len(loc.Mobs) == 0 {
		return false
	}

	var mob *config.MobInfo
	for i := range loc.Mobs {
		m := loc.Mobs[i]
		if strings.EqualFold(strings.TrimSpace(targetName), strings.TrimSpace(m.ID)) ||
			strings.EqualFold(strings.TrimSpace(targetName), strings.TrimSpace(m.Name)) {
			mob = &m
			break
		}
	}
	if mob == nil {
		return false
	}

	damage := int(math.Max(1, float64(attacker.Attack+attacker.Level*2-mob.Level)))
	narrative := fmt.Sprintf("%s 一招命中 %s，造成 %d 点伤害，战斗告捷。", attacker.Name, mob.Name, damage)
	s.sendWorldEvent(session, "narrative", narrative)
	s.broadcastRoomChat(attacker.LocationID, "system", "战斗", narrative)

	gainedExp := evaluateRewardFormula(world.Game.Combat.Rewards.ExpFormula, mob.Level, 10)
	gainedGold := evaluateRewardFormula(world.Game.Combat.Rewards.GoldFormula, mob.Level, 2)
	s.applyExpGain(attacker, gainedExp)
	attacker.Gold += gainedGold
	_ = s.engine.GetRepositories().Player.Update(attacker)
	s.sendWorldEvent(session, "system", fmt.Sprintf("击败%s，获得经验+%d 金币+%d。", mob.Name, gainedExp, gainedGold))
	s.advanceQuestsOnCombatWin(session, mob.ID, mob.Name)
	return true
}

func (s *Server) advanceQuestsOnMove(session *Session, locationID string) {
	s.advanceQuestsByTrigger(session, "location", map[string]string{"location_id": locationID})
}

func (s *Server) advanceQuestsOnNPCDialogue(session *Session, npcID string) {
	s.advanceQuestsByTrigger(session, "npc_dialogue", map[string]string{"npc_id": npcID})
}

func (s *Server) advanceQuestsOnCombatWin(session *Session, targetID, targetName string) {
	payload := map[string]string{
		"target_id":   targetID,
		"target_name": targetName,
	}
	s.advanceQuestsByTrigger(session, "combat_win", payload)
	s.failQuestsOnEvent(session, "combat_win", payload)
}

func (s *Server) failQuestsOnEvent(session *Session, eventType string, payload map[string]string) {
	if session == nil || session.PlayerID == "" {
		return
	}
	qr := s.engine.GetRepositories().Quest
	quests, err := qr.GetActiveQuests(session.PlayerID)
	if err != nil {
		return
	}
	for i := range quests {
		pq := quests[i]
		worldQuest, ok := s.engine.GetWorldConfig().Quests[pq.QuestID]
		if !ok {
			continue
		}
		for _, fc := range worldQuest.FailConditions {
			if matchFailCondition(fc, eventType, payload) {
				pq.Status = "failed"
				_ = qr.Update(&pq)
				s.sendQuestUpdate(session, pq.QuestID, pq.CurrentStage, "任务失败")
				break
			}
		}
	}
}

func (s *Server) expireTimedOutQuests(session *Session) {
	if session == nil || session.PlayerID == "" {
		return
	}
	qr := s.engine.GetRepositories().Quest
	quests, err := qr.GetActiveQuests(session.PlayerID)
	if err != nil {
		return
	}
	now := time.Now()
	for i := range quests {
		pq := quests[i]
		worldQuest, ok := s.engine.GetWorldConfig().Quests[pq.QuestID]
		if !ok {
			continue
		}
		if !questTimedOut(&pq, worldQuest, now) {
			continue
		}
		pq.Status = "failed"
		_ = qr.Update(&pq)
		s.sendQuestUpdate(session, pq.QuestID, pq.CurrentStage, "任务失败（超时）")
	}
}

func (s *Server) advanceQuestsByTrigger(session *Session, triggerType string, payload map[string]string) {
	if session == nil || session.PlayerID == "" {
		return
	}
	qr := s.engine.GetRepositories().Quest
	playerRepo := s.engine.GetRepositories().Player
	player, err := playerRepo.GetByID(session.PlayerID)
	if err != nil {
		return
	}
	quests, err := qr.GetActiveQuests(session.PlayerID)
	if err != nil || len(quests) == 0 {
		return
	}
	now := time.Now()
	for i := range quests {
		pq := quests[i]
		worldQuest, ok := s.engine.GetWorldConfig().Quests[pq.QuestID]
		if !ok {
			continue
		}

		if questTimedOut(&pq, worldQuest, now) {
			pq.Status = "failed"
			_ = qr.Update(&pq)
			s.sendQuestUpdate(session, pq.QuestID, pq.CurrentStage, "任务失败（超时）")
			continue
		}

		stage, found := getQuestStageByID(worldQuest, pq.CurrentStage)
		if !found {
			continue
		}

		met, progress := matchStageConditions(stage, triggerType, payload, pq.Progress)
		if !met {
			if progress != pq.Progress {
				pq.Progress = progress
				_ = qr.Update(&pq)
			}
			continue
		}

		if stage.NextStage == "" {
			pq.Status = "completed"
			pq.CompletedAt = &now
			pq.Progress = progress
			_ = qr.Update(&pq)
			s.applyStageActions(session, stage)
			s.applyQuestRewards(session, player, worldQuest)
			s.sendQuestUpdate(session, pq.QuestID, "", "任务已完成")
			continue
		}

		pq.CurrentStage = stage.NextStage
		pq.Progress = "{}"
		_ = qr.Update(&pq)
		s.applyStageActions(session, stage)
		s.sendQuestUpdate(session, pq.QuestID, stage.NextStage, "任务阶段已推进")
	}
}

func (s *Server) applyStageActions(session *Session, stage config.QuestStage) {
	for _, action := range stage.Actions {
		switch strings.ToLower(strings.TrimSpace(action.Type)) {
		case "dialogue":
			if strings.TrimSpace(action.Text) != "" {
				s.sendWorldEvent(session, "narrative", action.Text)
			}
		case "narrative":
			if strings.TrimSpace(action.Text) != "" {
				s.sendWorldEvent(session, "narrative", action.Text)
			}
		}
	}
}

func questTimedOut(pq *storage.PlayerQuest, quest config.QuestConfig, now time.Time) bool {
	if quest.TimeLimit <= 0 {
		return false
	}
	return now.Sub(pq.StartedAt) > time.Duration(quest.TimeLimit)*time.Second
}

func getQuestStageByID(quest config.QuestConfig, stageID string) (config.QuestStage, bool) {
	for _, st := range quest.Stages {
		if st.ID == stageID {
			return st, true
		}
	}
	return config.QuestStage{}, false
}

func matchStageConditions(stage config.QuestStage, triggerType string, payload map[string]string, progressRaw string) (bool, string) {
	progress := map[string]int{}
	if strings.TrimSpace(progressRaw) != "" && strings.TrimSpace(progressRaw) != "{}" {
		_ = json.Unmarshal([]byte(progressRaw), &progress)
	}

	if len(stage.Conditions) == 0 {
		out, _ := json.Marshal(progress)
		return true, string(out)
	}

	for _, cond := range stage.Conditions {
		ct := strings.ToLower(strings.TrimSpace(cond.Type))
		if ct != triggerType {
			out, _ := json.Marshal(progress)
			return false, string(out)
		}
		switch ct {
		case "npc_dialogue":
			if strings.TrimSpace(cond.NPCID) != "" && !strings.EqualFold(strings.TrimSpace(cond.NPCID), strings.TrimSpace(payload["npc_id"])) {
				out, _ := json.Marshal(progress)
				return false, string(out)
			}
		case "location":
			if strings.TrimSpace(cond.LocationID) != "" && !strings.EqualFold(strings.TrimSpace(cond.LocationID), strings.TrimSpace(payload["location_id"])) {
				out, _ := json.Marshal(progress)
				return false, string(out)
			}
		case "combat_win":
			targetID := strings.TrimSpace(payload["target_id"])
			targetName := strings.TrimSpace(payload["target_name"])
			expect := strings.TrimSpace(cond.Target)
			if expect != "" && !strings.EqualFold(expect, targetID) && !strings.EqualFold(expect, targetName) {
				out, _ := json.Marshal(progress)
				return false, string(out)
			}
			need := cond.Count
			if need <= 1 {
				continue
			}
			key := "combat_win:" + strings.ToLower(expect)
			if key == "combat_win:" {
				key = "combat_win:any"
			}
			progress[key]++
			if progress[key] < need {
				out, _ := json.Marshal(progress)
				return false, string(out)
			}
		default:
			out, _ := json.Marshal(progress)
			return false, string(out)
		}
	}

	out, _ := json.Marshal(progress)
	return true, string(out)
}

func matchFailCondition(fc config.QuestFailCondition, eventType string, payload map[string]string) bool {
	ft := strings.ToLower(strings.TrimSpace(fc.Type))
	et := strings.ToLower(strings.TrimSpace(eventType))
	if ft == "" || et == "" {
		return false
	}

	switch ft {
	case "death":
		return et == "death"
	case "move", "location":
		if et != "move" && et != "location" {
			return false
		}
		if strings.TrimSpace(fc.LocationID) == "" {
			return true
		}
		return strings.EqualFold(strings.TrimSpace(fc.LocationID), strings.TrimSpace(payload["location_id"]))
	case "leave_location":
		if et != "move" && et != "location" {
			return false
		}
		loc := strings.TrimSpace(fc.LocationID)
		if loc == "" {
			return false
		}
		return !strings.EqualFold(loc, strings.TrimSpace(payload["location_id"]))
	case "npc_dialogue":
		if et != "npc_dialogue" {
			return false
		}
		if strings.TrimSpace(fc.NPCID) == "" {
			return true
		}
		return strings.EqualFold(strings.TrimSpace(fc.NPCID), strings.TrimSpace(payload["npc_id"]))
	case "combat_win":
		if et != "combat_win" {
			return false
		}
		expect := strings.TrimSpace(fc.Target)
		if expect == "" {
			return true
		}
		return strings.EqualFold(expect, strings.TrimSpace(payload["target_id"])) ||
			strings.EqualFold(expect, strings.TrimSpace(payload["target_name"]))
	default:
		return false
	}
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
		title := ""
		faction := ""
		desc := ""
		if npcCfg, exists := worldCfg.NPCs[npcID]; exists {
			name = npcCfg.Name
			title = npcCfg.Title
			faction = npcCfg.Faction
			desc = strings.TrimSpace(npcCfg.Description)
		}
		npcs = append(npcs, map[string]interface{}{
			"id":          npcID,
			"name":        name,
			"title":       title,
			"faction":     faction,
			"description": desc,
		})
	}

	mobs := make([]map[string]interface{}, 0, len(locCfg.Mobs))
	for _, m := range locCfg.Mobs {
		mobs = append(mobs, map[string]interface{}{
			"id":           m.ID,
			"name":         m.Name,
			"level":        m.Level,
			"respawn_time": m.RespawnTime,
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
		"type":        locCfg.Type,
		"description": strings.TrimSpace(locCfg.Description),
		"features":    append([]string{}, locCfg.Features...),
		"npcs":        npcs,
		"mobs":        mobs,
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
	s.sendWorldEvent(session, "narrative", "【村长】笑着向你点头：先看看四周（look），再与身边人物交谈。")
	s.sendWorldEvent(session, "system", "建议输入："+s.buildInputHint(session))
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

type talkInput struct {
	Target string
	Input  string
}

func parseTalkInput(text string) talkInput {
	t := strings.TrimSpace(text)
	l := strings.ToLower(t)
	if strings.HasPrefix(l, "talk ") {
		body := strings.TrimSpace(t[5:])
		parts := strings.Fields(body)
		if len(parts) == 0 {
			return talkInput{}
		}
		target := parts[0]
		input := strings.TrimSpace(strings.TrimPrefix(body, target))
		return talkInput{Target: target, Input: input}
	}
	if strings.HasPrefix(t, "对话 ") {
		body := strings.TrimSpace(strings.TrimPrefix(t, "对话 "))
		parts := strings.Fields(body)
		if len(parts) == 0 {
			return talkInput{}
		}
		target := parts[0]
		input := strings.TrimSpace(strings.TrimPrefix(body, target))
		return talkInput{Target: target, Input: input}
	}
	if strings.HasPrefix(t, "和") && strings.Contains(t, "说") {
		body := strings.TrimPrefix(t, "和")
		parts := strings.SplitN(body, "说", 2)
		if len(parts) > 0 {
			out := talkInput{Target: strings.TrimSpace(parts[0])}
			if len(parts) > 1 {
				out.Input = strings.TrimSpace(parts[1])
			}
			return out
		}
	}
	return talkInput{}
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

func parseGuildCreateFromInput(text string) string {
	t := strings.TrimSpace(text)
	l := strings.ToLower(t)
	if strings.HasPrefix(t, "创建帮派 ") {
		return strings.TrimSpace(strings.TrimPrefix(t, "创建帮派 "))
	}
	if strings.HasPrefix(t, "建帮 ") {
		return strings.TrimSpace(strings.TrimPrefix(t, "建帮 "))
	}
	if strings.HasPrefix(l, "guild create ") {
		return strings.TrimSpace(t[len("guild create "):])
	}
	return ""
}

func parseFactionInfoFromInput(text string) bool {
	t := strings.TrimSpace(strings.ToLower(text))
	switch t {
	case "门派", "faction", "门派信息", "查看门派":
		return true
	}
	return strings.Contains(t, "门派") && strings.Contains(t, "信息")
}

func (s *Server) buildInputHint(session *Session) string {
	player, err := s.engine.GetRepositories().Player.GetByID(session.PlayerID)
	if err != nil {
		return "look、帮助、状态"
	}
	room := s.buildRoomData(player.LocationID)
	parts := []string{"look", "状态", "任务", "门派"}

	if exits, ok := room["exits"].([]map[string]interface{}); ok && len(exits) > 0 {
		if dir, ok := exits[0]["direction"].(string); ok && dir != "" {
			parts = append(parts, dir)
		}
	}
	if npcs, ok := room["npcs"].([]map[string]interface{}); ok && len(npcs) > 0 {
		if name, ok := npcs[0]["name"].(string); ok && strings.TrimSpace(name) != "" {
			parts = append(parts, "talk "+name)
		}
	}
	parts = append(parts, "创建帮派 帮名")
	return strings.Join(parts, "、")
}

func (s *Server) checkQuestPrerequisites(player *storage.Player, quest config.QuestConfig) (bool, string) {
	minLevel := quest.Prerequisites.Level["min"]
	maxLevel := quest.Prerequisites.Level["max"]
	if minLevel > 0 && player.Level < minLevel {
		return false, fmt.Sprintf("任务需要等级达到%d。", minLevel)
	}
	if maxLevel > 0 && player.Level > maxLevel {
		return false, fmt.Sprintf("任务要求等级不高于%d。", maxLevel)
	}

	if len(quest.Prerequisites.Factions) > 0 {
		matched := false
		for _, fid := range quest.Prerequisites.Factions {
			if player.FactionID == fid {
				matched = true
				break
			}
		}
		if !matched {
			return false, "当前门派不满足该任务要求。"
		}
	}

	for _, pre := range quest.Prerequisites.Completed {
		if strings.TrimSpace(pre) == "" {
			continue
		}
		if !s.engine.GetRepositories().Quest.HasCompletedQuest(player.ID, pre) {
			return false, fmt.Sprintf("需先完成前置任务：%s。", pre)
		}
	}
	return true, ""
}

func (s *Server) applyQuestRewards(session *Session, player *storage.Player, quest config.QuestConfig) {
	rewards := quest.Rewards
	if rewards.Exp > 0 {
		s.applyExpGain(player, rewards.Exp)
	}
	if rewards.Gold > 0 {
		player.Gold += rewards.Gold
	}
	_ = s.engine.GetRepositories().Player.Update(player)

	itemLines := make([]string, 0, len(rewards.Items))
	for _, rewardItem := range rewards.Items {
		itemCfg, ok := s.engine.GetWorldConfig().Items[rewardItem.ID]
		if !ok {
			continue
		}
		if err := s.engine.GetRepositories().Inventory.AddItem(player.ID, rewardItem.ID, rewardItem.Quantity, itemCfg.Stackable, itemCfg.MaxStack); err == nil {
			itemName := rewardItem.ID
			if strings.TrimSpace(itemCfg.Name) != "" {
				itemName = itemCfg.Name
			}
			itemLines = append(itemLines, fmt.Sprintf("%s x%d", itemName, rewardItem.Quantity))
		}
	}

	msg := fmt.Sprintf("任务奖励：经验+%d 金币+%d", rewards.Exp, rewards.Gold)
	if len(itemLines) > 0 {
		msg += " 物品：" + strings.Join(itemLines, "，")
	}
	s.sendWorldEvent(session, "system", msg)
}

func (s *Server) applyExpGain(player *storage.Player, gained int) {
	if gained <= 0 {
		return
	}
	worldCfg := s.engine.GetWorldConfig()
	player.Exp += gained
	maxLevel := worldCfg.Game.Level.MaxLevel
	if maxLevel <= 0 {
		maxLevel = 100
	}
	for player.Level < maxLevel {
		need := expToNextLevel(worldCfg, player.Level)
		if need <= 0 || player.Exp < need {
			break
		}
		player.Exp -= need
		player.Level++
		player.MaxHP += worldCfg.Game.Attributes.HPPerLevel
		player.MaxMP += worldCfg.Game.Attributes.MPPerLevel
		player.Attack += worldCfg.Game.Attributes.AttackPerLevel
		player.Defense += worldCfg.Game.Attributes.DefensePerLevel
		player.HP = player.MaxHP
		player.MP = player.MaxMP
	}
}

func expToNextLevel(worldCfg *config.WorldConfig, level int) int {
	base := worldCfg.Game.Level.BaseExp
	if base <= 0 {
		base = 100
	}
	formula := strings.TrimSpace(strings.ToLower(worldCfg.Game.Level.ExpFormula))
	switch formula {
	case "", "base * (1.5 ^ (level - 1))":
		v := float64(base) * math.Pow(1.5, float64(level-1))
		return int(math.Max(1, math.Round(v)))
	case "base * level":
		return int(math.Max(1, float64(base*maxInt(level, 1))))
	default:
		if strings.Contains(formula, "1.5") && strings.Contains(formula, "level") {
			v := float64(base) * math.Pow(1.5, float64(level-1))
			return int(math.Max(1, math.Round(v)))
		}
		return int(math.Max(1, float64(base*maxInt(level, 1))))
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func isSafeZone(worldCfg *config.WorldConfig, locationID string) bool {
	for _, zone := range worldCfg.Game.PK.SafeZones {
		if strings.TrimSpace(zone) == locationID {
			return true
		}
	}
	return false
}

func computeBaseDamage(baseFormula string, attacker, defender *storage.Player) int {
	formula := strings.ToLower(strings.TrimSpace(baseFormula))
	switch formula {
	case "", "attacker.attack - defender.defense":
		return attacker.Attack - defender.Defense
	case "attacker.attack":
		return attacker.Attack
	case "attacker.attack - (defender.defense / 2)", "attacker.attack - defender.defense / 2":
		return attacker.Attack - defender.Defense/2
	default:
		// fallback: recognize the main expected operands to keep config tolerant.
		if strings.Contains(formula, "attacker.attack") && strings.Contains(formula, "defender.defense") {
			return attacker.Attack - defender.Defense
		}
		if strings.Contains(formula, "attacker.attack") {
			return attacker.Attack
		}
		return attacker.Attack - defender.Defense
	}
}

func applyDamageVariance(base int, variance float64, r *rand.Rand) int {
	if base <= 0 || variance <= 0 {
		return base
	}
	if variance > 1 {
		variance = 1
	}
	factor := 1 - variance + r.Float64()*(2*variance)
	return int(math.Round(float64(base) * factor))
}

func applyCrit(damage int, critChance, critMultiplier float64, r *rand.Rand) int {
	if damage <= 0 || critChance <= 0 {
		return damage
	}
	if critChance > 1 {
		critChance = 1
	}
	if critMultiplier <= 1 {
		critMultiplier = 1
	}
	if r.Float64() < critChance {
		return int(math.Round(float64(damage) * critMultiplier))
	}
	return damage
}

func evaluateRewardFormula(formula string, enemyLevel int, defaultMultiplier int) int {
	expr := strings.ToLower(strings.TrimSpace(formula))
	if enemyLevel < 1 {
		enemyLevel = 1
	}
	if expr == "" {
		return enemyLevel * defaultMultiplier
	}
	switch expr {
	case "enemy.level * 10":
		return enemyLevel * 10
	case "enemy.level * 2":
		return enemyLevel * 2
	case "enemy.level":
		return enemyLevel
	default:
		if strings.Contains(expr, "enemy.level *") {
			parts := strings.Split(expr, "*")
			if len(parts) == 2 {
				n, err := strconv.Atoi(strings.TrimSpace(parts[1]))
				if err == nil {
					return enemyLevel * n
				}
			}
		}
		if strings.Contains(expr, "enemy.level") {
			return enemyLevel * defaultMultiplier
		}
		return enemyLevel * defaultMultiplier
	}
}
