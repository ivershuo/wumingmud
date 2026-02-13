package websocket

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/ivershuo/wumingmud/internal/auth"
	"github.com/ivershuo/wumingmud/internal/observability"
	"github.com/ivershuo/wumingmud/internal/storage"
	"gorm.io/gorm"
)

type authRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Name     string `json:"name,omitempty"`
}

type authResponse struct {
	Success bool        `json:"success"`
	Data    interface{} `json:"data,omitempty"`
	Error   string      `json:"error,omitempty"`
	Message string      `json:"message,omitempty"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeAuthError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}

	var req authRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		observability.Error(r.Context(), "auth.login.invalid_json", err, observability.Fields{
			"phase": "auth_http",
		})
		s.writeAuthError(w, r, http.StatusBadRequest, "invalid_json", "Invalid request body")
		return
	}

	if req.Username == "" || req.Password == "" {
		s.writeAuthError(w, r, http.StatusBadRequest, "invalid_input", "username and password are required")
		return
	}

	playerRepo := s.engine.GetRepositories().Player
	player, err := playerRepo.GetByUsername(req.Username)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			s.writeAuthError(w, r, http.StatusUnauthorized, "invalid_credentials", "用户名或密码错误")
			return
		}
		observability.Error(r.Context(), "auth.login.lookup_failed", err, observability.Fields{
			"phase":    "auth_http",
			"username": req.Username,
		})
		s.writeAuthError(w, r, http.StatusInternalServerError, "internal_error", "Login failed")
		return
	}

	switch {
	case auth.IsHashedPassword(player.Password):
		if !auth.VerifyPassword(req.Password, player.Password) {
			s.writeAuthError(w, r, http.StatusUnauthorized, "invalid_credentials", "用户名或密码错误")
			return
		}
	default:
		// Backward compatibility: support one-time plaintext login and upgrade to hash.
		if player.Password != req.Password {
			s.writeAuthError(w, r, http.StatusUnauthorized, "invalid_credentials", "用户名或密码错误")
			return
		}
		hashed, err := auth.HashPassword(req.Password)
		if err != nil {
			observability.Error(r.Context(), "auth.login.password_upgrade_hash_failed", err, observability.Fields{
				"phase":     "auth_http",
				"player_id": player.ID,
			})
			s.writeAuthError(w, r, http.StatusInternalServerError, "internal_error", "Login failed")
			return
		}
		player.Password = hashed
		if err := playerRepo.Update(player); err != nil {
			observability.Error(r.Context(), "auth.login.password_upgrade_save_failed", err, observability.Fields{
				"phase":     "auth_http",
				"player_id": player.ID,
			})
			s.writeAuthError(w, r, http.StatusInternalServerError, "internal_error", "Login failed")
			return
		}
		observability.Info(r.Context(), "auth.login.password_upgraded", observability.Fields{
			"phase":     "auth_http",
			"player_id": player.ID,
		})
	}

	session, err := s.createSession(player.ID)
	if err != nil {
		observability.Error(r.Context(), "auth.login.session_create_failed", err, observability.Fields{
			"phase":     "auth_http",
			"player_id": player.ID,
		})
		s.writeAuthError(w, r, http.StatusInternalServerError, "internal_error", "Login failed")
		return
	}

	if err := playerRepo.UpdateLastLogin(player.ID); err != nil {
		observability.Error(r.Context(), "auth.login.update_last_login_failed", err, observability.Fields{
			"phase":     "auth_http",
			"player_id": player.ID,
		})
	}

	observability.Info(r.Context(), "auth.login.success", observability.Fields{
		"phase":     "auth_http",
		"player_id": player.ID,
		"username":  req.Username,
	})

	s.writeAuthSuccess(w, r, session, player)
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeAuthError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}

	var req authRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		observability.Error(r.Context(), "auth.register.invalid_json", err, observability.Fields{
			"phase": "auth_http",
		})
		s.writeAuthError(w, r, http.StatusBadRequest, "invalid_json", "Invalid request body")
		return
	}

	if req.Username == "" || req.Password == "" || req.Name == "" {
		s.writeAuthError(w, r, http.StatusBadRequest, "invalid_input", "username, password and name are required")
		return
	}

	playerRepo := s.engine.GetRepositories().Player
	if _, err := playerRepo.GetByUsername(req.Username); err == nil {
		s.writeAuthError(w, r, http.StatusConflict, "username_exists", "用户名已存在")
		return
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		observability.Error(r.Context(), "auth.register.lookup_failed", err, observability.Fields{
			"phase":    "auth_http",
			"username": req.Username,
		})
		s.writeAuthError(w, r, http.StatusInternalServerError, "internal_error", "Register failed")
		return
	}

	hashedPassword, err := auth.HashPassword(req.Password)
	if err != nil {
		observability.Error(r.Context(), "auth.register.hash_password_failed", err, observability.Fields{
			"phase":    "auth_http",
			"username": req.Username,
		})
		s.writeAuthError(w, r, http.StatusInternalServerError, "internal_error", "Register failed")
		return
	}

	player := &storage.Player{
		ID:         uuid.NewString(),
		Username:   req.Username,
		Password:   hashedPassword,
		Name:       req.Name,
		Level:      1,
		LocationID: "newbie_village",
		Status:     "offline",
	}
	if worldCfg := s.engine.GetWorldConfig(); worldCfg != nil {
		if loc := worldCfg.Game.Respawn.Location; loc != "" {
			player.LocationID = loc
		}
		player.MaxHP = 100
		player.MaxMP = 50
		player.Attack = 10
		player.Defense = 5
		player.HP = player.MaxHP
		player.MP = player.MaxMP
	}
	if err := playerRepo.Create(player); err != nil {
		observability.Error(r.Context(), "auth.register.create_player_failed", err, observability.Fields{
			"phase":    "auth_http",
			"username": req.Username,
		})
		s.writeAuthError(w, r, http.StatusInternalServerError, "internal_error", "Register failed")
		return
	}

	session, err := s.createSession(player.ID)
	if err != nil {
		observability.Error(r.Context(), "auth.register.session_create_failed", err, observability.Fields{
			"phase":     "auth_http",
			"player_id": player.ID,
		})
		s.writeAuthError(w, r, http.StatusInternalServerError, "internal_error", "Register failed")
		return
	}

	observability.Info(r.Context(), "auth.register.success", observability.Fields{
		"phase":     "auth_http",
		"player_id": player.ID,
		"username":  req.Username,
	})

	s.writeAuthSuccess(w, r, session, player)
}

func (s *Server) createSession(playerID string) (*storage.Session, error) {
	session := &storage.Session{
		ID:        uuid.NewString(),
		PlayerID:  playerID,
		Token:     uuid.NewString(),
		ExpiresAt: time.Now().Add(time.Duration(s.sessionTimeout) * time.Second),
		CreatedAt: time.Now(),
	}
	if err := s.engine.GetRepositories().Session.Create(session); err != nil {
		return nil, err
	}
	return session, nil
}

func (s *Server) writeAuthSuccess(w http.ResponseWriter, r *http.Request, session *storage.Session, player *storage.Player) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(authResponse{
		Success: true,
		Data: map[string]interface{}{
			"token":      session.Token,
			"expires_in": int(time.Until(session.ExpiresAt).Seconds()),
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
	})
	observability.Info(r.Context(), "auth.http.response", observability.Fields{
		"phase":       "auth_http",
		"status_code": http.StatusOK,
		"player_id":   player.ID,
	})
}

func (s *Server) writeAuthError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(authResponse{
		Success: false,
		Error:   code,
		Message: message,
	})
	observability.Info(r.Context(), "auth.http.error", observability.Fields{
		"phase":       "auth_http",
		"status_code": status,
		"error_code":  code,
		"message":     message,
	})
}
