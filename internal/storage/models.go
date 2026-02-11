package storage

import (
	"time"
)

type Player struct {
	ID        string `gorm:"primaryKey;type:text"`
	Username  string `gorm:"uniqueIndex;not null;type:text"`
	Password  string `gorm:"not null;type:text"`
	Name      string `gorm:"type:text"`
	Level     int    `gorm:"default:1"`
	Exp       int    `gorm:"default:0"`
	FactionID string `gorm:"type:text;index"`
	GuildID   string `gorm:"type:text;index"`

	HP      int `gorm:"default:100"`
	MaxHP   int `gorm:"default:100"`
	MP      int `gorm:"default:50"`
	MaxMP   int `gorm:"default:50"`
	Attack  int `gorm:"default:10"`
	Defense int `gorm:"default:5"`

	Gold int `gorm:"default:0"`

	LocationID string `gorm:"type:text;default:'newbie_village'"`
	Status     string `gorm:"type:text;default:'offline'"`

	LastLoginAt *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time

	Inventory []InventoryItem `gorm:"foreignKey:PlayerID"`
	Quests    []PlayerQuest   `gorm:"foreignKey:PlayerID"`
}

type Session struct {
	ID        string    `gorm:"primaryKey;type:text"`
	PlayerID  string    `gorm:"not null;type:text;index"`
	Token     string    `gorm:"uniqueIndex;not null;type:text"`
	ExpiresAt time.Time `gorm:"not null"`
	CreatedAt time.Time

	Player Player `gorm:"foreignKey:PlayerID"`
}

type InventoryItem struct {
	ID        string `gorm:"primaryKey;type:text"`
	PlayerID  string `gorm:"not null;type:text;index"`
	ItemID    string `gorm:"not null;type:text"`
	Quantity  int    `gorm:"default:1"`
	Equipped  bool   `gorm:"default:false"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Guild struct {
	ID         string `gorm:"primaryKey;type:text"`
	Name       string `gorm:"uniqueIndex;not null;type:text"`
	LeaderID   string `gorm:"not null;type:text;index"`
	MaxMembers int    `gorm:"default:50"`
	CreatedAt  time.Time
	UpdatedAt  time.Time

	Members []GuildMember `gorm:"foreignKey:GuildID"`
}

type GuildMember struct {
	ID       string `gorm:"primaryKey;type:text"`
	GuildID  string `gorm:"not null;type:text;index"`
	PlayerID string `gorm:"not null;type:text;index"`
	Role     string `gorm:"type:text;default:'member'"`
	JoinedAt time.Time

	Guild  Guild  `gorm:"foreignKey:GuildID"`
	Player Player `gorm:"foreignKey:PlayerID"`
}

type PlayerQuest struct {
	ID           string `gorm:"primaryKey;type:text"`
	PlayerID     string `gorm:"not null;type:text;index"`
	QuestID      string `gorm:"not null;type:text;index"`
	Status       string `gorm:"type:text;default:'active'"`
	CurrentStage string `gorm:"type:text"`
	Progress     string `gorm:"type:text"`
	StartedAt    time.Time
	CompletedAt  *time.Time
}

type CombatLog struct {
	ID         string `gorm:"primaryKey;type:text"`
	Type       string `gorm:"not null;type:text"`
	AttackerID string `gorm:"type:text;index"`
	DefenderID string `gorm:"type:text;index"`
	WinnerID   string `gorm:"type:text"`
	Rounds     string `gorm:"type:text"`
	Narrative  string `gorm:"type:text"`
	CreatedAt  time.Time
}

type WorldStateRecord struct {
	ID            int    `gorm:"primaryKey"`
	Day           int    `gorm:"default:1"`
	Hour          int    `gorm:"default:0"`
	GlobalTension int    `gorm:"default:0"`
	NarrativeFlux int    `gorm:"default:0"`
	Factions      string `gorm:"type:text"`
	Flags         string `gorm:"type:text"`
	UpdatedAt     time.Time
}

type ChatHistory struct {
	ID         string `gorm:"primaryKey;type:text"`
	Type       string `gorm:"not null;type:text"`
	SenderID   string `gorm:"type:text;index"`
	ReceiverID string `gorm:"type:text;index"`
	GuildID    string `gorm:"type:text;index"`
	Content    string `gorm:"not null;type:text"`
	CreatedAt  time.Time
}

type SystemLog struct {
	ID        int    `gorm:"primaryKey;autoIncrement"`
	Level     string `gorm:"not null;type:text;index"`
	Category  string `gorm:"type:text;index"`
	Message   string `gorm:"not null;type:text"`
	Metadata  string `gorm:"type:text"`
	CreatedAt time.Time
}

func Migrate(db *DB) error {
	return db.AutoMigrate(
		&Player{},
		&Session{},
		&InventoryItem{},
		&Guild{},
		&GuildMember{},
		&PlayerQuest{},
		&CombatLog{},
		&WorldStateRecord{},
		&ChatHistory{},
		&SystemLog{},
	)
}
