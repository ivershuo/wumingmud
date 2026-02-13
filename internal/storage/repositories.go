package storage

import (
	"time"

	"github.com/google/uuid"
)

type PlayerRepository struct {
	db *DB
}

func NewPlayerRepository(db *DB) *PlayerRepository {
	return &PlayerRepository{db: db}
}

func (r *PlayerRepository) Create(player *Player) error {
	return r.db.Create(player).Error
}

func (r *PlayerRepository) GetByID(id string) (*Player, error) {
	var player Player
	result := r.db.Where("id = ?", id).First(&player)
	return &player, result.Error
}

func (r *PlayerRepository) GetByUsername(username string) (*Player, error) {
	var player Player
	result := r.db.Where("username = ?", username).First(&player)
	return &player, result.Error
}

func (r *PlayerRepository) GetByName(name string) (*Player, error) {
	var player Player
	result := r.db.Where("name = ?", name).First(&player)
	return &player, result.Error
}

func (r *PlayerRepository) GetOnlinePlayers() ([]Player, error) {
	var players []Player
	result := r.db.Where("status = ?", "online").Find(&players)
	return players, result.Error
}

func (r *PlayerRepository) GetPlayersAtLocation(locationID string) ([]Player, error) {
	var players []Player
	result := r.db.Where("location_id = ? AND status = ?", locationID, "online").Find(&players)
	return players, result.Error
}

func (r *PlayerRepository) Update(player *Player) error {
	return r.db.Save(player).Error
}

func (r *PlayerRepository) UpdateStatus(id, status string) error {
	return r.db.Model(&Player{}).Where("id = ?", id).Update("status", status).Error
}

func (r *PlayerRepository) UpdateLocation(id, locationID string) error {
	return r.db.Model(&Player{}).Where("id = ?", id).Update("location_id", locationID).Error
}

func (r *PlayerRepository) UpdateLastLogin(id string) error {
	now := time.Now()
	return r.db.Model(&Player{}).Where("id = ?", id).Update("last_login_at", &now).Error
}

func (r *PlayerRepository) UpdateOfflinePlayers(timeout time.Duration) error {
	cutoff := time.Now().Add(-timeout)
	return r.db.Model(&Player{}).
		Where("status = ? AND last_login_at < ?", "online", cutoff).
		Update("status", "offline").Error
}

type SessionRepository struct {
	db *DB
}

func NewSessionRepository(db *DB) *SessionRepository {
	return &SessionRepository{db: db}
}

func (r *SessionRepository) Create(session *Session) error {
	return r.db.Create(session).Error
}

func (r *SessionRepository) GetByToken(token string) (*Session, error) {
	var session Session
	result := r.db.Preload("Player").Where("token = ?", token).First(&session)
	return &session, result.Error
}

func (r *SessionRepository) GetByPlayerID(playerID string) (*Session, error) {
	var session Session
	result := r.db.Where("player_id = ?", playerID).First(&session)
	return &session, result.Error
}

func (r *SessionRepository) Delete(id string) error {
	return r.db.Where("id = ?", id).Delete(&Session{}).Error
}

func (r *SessionRepository) DeleteExpired() error {
	return r.db.Where("expires_at < ?", time.Now()).Delete(&Session{}).Error
}

type GuildRepository struct {
	db *DB
}

func NewGuildRepository(db *DB) *GuildRepository {
	return &GuildRepository{db: db}
}

func (r *GuildRepository) Create(guild *Guild) error {
	return r.db.Create(guild).Error
}

func (r *GuildRepository) GetByID(id string) (*Guild, error) {
	var guild Guild
	result := r.db.Preload("Members.Player").Where("id = ?", id).First(&guild)
	return &guild, result.Error
}

func (r *GuildRepository) GetByName(name string) (*Guild, error) {
	var guild Guild
	result := r.db.Where("name = ?", name).First(&guild)
	return &guild, result.Error
}

func (r *GuildRepository) GetPlayerGuild(playerID string) (*Guild, error) {
	var member GuildMember
	result := r.db.Where("player_id = ?", playerID).First(&member)
	if result.Error != nil {
		return nil, result.Error
	}

	return r.GetByID(member.GuildID)
}

func (r *GuildRepository) AddMember(guildID, playerID, role string) error {
	member := &GuildMember{
		ID:       uuid.NewString(),
		GuildID:  guildID,
		PlayerID: playerID,
		Role:     role,
		JoinedAt: time.Now(),
	}
	return r.db.Create(member).Error
}

func (r *GuildRepository) RemoveMember(guildID, playerID string) error {
	return r.db.Where("guild_id = ? AND player_id = ?", guildID, playerID).Delete(&GuildMember{}).Error
}

func (r *GuildRepository) Update(guild *Guild) error {
	return r.db.Save(guild).Error
}

type QuestRepository struct {
	db *DB
}

func NewQuestRepository(db *DB) *QuestRepository {
	return &QuestRepository{db: db}
}

func (r *QuestRepository) Create(playerQuest *PlayerQuest) error {
	return r.db.Create(playerQuest).Error
}

func (r *QuestRepository) GetByID(id string) (*PlayerQuest, error) {
	var quest PlayerQuest
	result := r.db.Where("id = ?", id).First(&quest)
	return &quest, result.Error
}

func (r *QuestRepository) GetActiveQuests(playerID string) ([]PlayerQuest, error) {
	var quests []PlayerQuest
	result := r.db.Where("player_id = ? AND status = ?", playerID, "active").Find(&quests)
	return quests, result.Error
}

func (r *QuestRepository) GetPlayerQuests(playerID, questID string) (*PlayerQuest, error) {
	var quest PlayerQuest
	result := r.db.Where("player_id = ? AND quest_id = ?", playerID, questID).First(&quest)
	return &quest, result.Error
}

func (r *QuestRepository) Update(playerQuest *PlayerQuest) error {
	return r.db.Save(playerQuest).Error
}

func (r *QuestRepository) HasCompletedQuest(playerID, questID string) bool {
	var count int64
	r.db.Model(&PlayerQuest{}).Where("player_id = ? AND quest_id = ? AND status = ?",
		playerID, questID, "completed").Count(&count)
	return count > 0
}

type InventoryRepository struct {
	db *DB
}

func NewInventoryRepository(db *DB) *InventoryRepository {
	return &InventoryRepository{db: db}
}

func (r *InventoryRepository) AddItem(playerID, itemID string, quantity int, stackable bool, maxStack int) error {
	if quantity <= 0 {
		return nil
	}
	if !stackable {
		for i := 0; i < quantity; i++ {
			if err := r.db.Create(&InventoryItem{
				ID:       uuid.NewString(),
				PlayerID: playerID,
				ItemID:   itemID,
				Quantity: 1,
			}).Error; err != nil {
				return err
			}
		}
		return nil
	}

	if maxStack <= 0 {
		maxStack = 99
	}

	left := quantity
	var stacks []InventoryItem
	if err := r.db.Where("player_id = ? AND item_id = ? AND equipped = ?", playerID, itemID, false).Find(&stacks).Error; err != nil {
		return err
	}

	for i := range stacks {
		if left <= 0 {
			break
		}
		room := maxStack - stacks[i].Quantity
		if room <= 0 {
			continue
		}
		add := room
		if left < add {
			add = left
		}
		stacks[i].Quantity += add
		left -= add
		if err := r.db.Save(&stacks[i]).Error; err != nil {
			return err
		}
	}

	for left > 0 {
		qty := maxStack
		if left < qty {
			qty = left
		}
		if err := r.db.Create(&InventoryItem{
			ID:       uuid.NewString(),
			PlayerID: playerID,
			ItemID:   itemID,
			Quantity: qty,
		}).Error; err != nil {
			return err
		}
		left -= qty
	}
	return nil
}

type ChatRepository struct {
	db *DB
}

func NewChatRepository(db *DB) *ChatRepository {
	return &ChatRepository{db: db}
}

func (r *ChatRepository) Create(chat *ChatHistory) error {
	return r.db.Create(chat).Error
}

func (r *ChatRepository) GetRecentMessages(limit int) ([]ChatHistory, error) {
	var messages []ChatHistory
	result := r.db.Order("created_at DESC").Limit(limit).Find(&messages)
	return messages, result.Error
}

func (r *ChatRepository) GetRoomMessages(locationID string, limit int) ([]ChatHistory, error) {
	var messages []ChatHistory
	result := r.db.Where("type = ? AND location_id = ?", "room", locationID).
		Order("created_at DESC").Limit(limit).Find(&messages)
	return messages, result.Error
}

type WorldStateRepository struct {
	db *DB
}

func NewWorldStateRepository(db *DB) *WorldStateRepository {
	return &WorldStateRepository{db: db}
}

func (r *WorldStateRepository) Get() (*WorldStateRecord, error) {
	var state WorldStateRecord
	result := r.db.Where("id = ?", 1).First(&state)
	if result.Error != nil {
		state = WorldStateRecord{
			ID:            1,
			Day:           1,
			Hour:          0,
			GlobalTension: 0,
			NarrativeFlux: 0,
			Factions:      "{}",
			Flags:         "{}",
		}
		r.db.Create(&state)
	}
	return &state, nil
}

func (r *WorldStateRepository) Update(state *WorldStateRecord) error {
	return r.db.Save(state).Error
}

type CombatLogRepository struct {
	db *DB
}

func NewCombatLogRepository(db *DB) *CombatLogRepository {
	return &CombatLogRepository{db: db}
}

func (r *CombatLogRepository) Create(log *CombatLog) error {
	return r.db.Create(log).Error
}

func (r *CombatLogRepository) GetByID(id string) (*CombatLog, error) {
	var log CombatLog
	result := r.db.Where("id = ?", id).First(&log)
	return &log, result.Error
}

func (r *CombatLogRepository) GetPlayerLogs(playerID string, limit int) ([]CombatLog, error) {
	var logs []CombatLog
	result := r.db.Where("attacker_id = ? OR defender_id = ?", playerID, playerID).
		Order("created_at DESC").Limit(limit).Find(&logs)
	return logs, result.Error
}
