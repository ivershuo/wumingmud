package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type WorldConfig struct {
	Game      GameConfig
	Factions  map[string]FactionConfig
	Locations map[string]LocationConfig
	NPCs      map[string]NPCConfig
	Items     map[string]ItemConfig
	Quests    map[string]QuestConfig
}

type GameConfig struct {
	Name       string `yaml:"name"`
	Version    string `yaml:"version"`
	DSLVersion string `yaml:"dsl_version"`

	Level      LevelConfig      `yaml:"level"`
	Attributes AttributesConfig `yaml:"attributes"`
	Respawn    RespawnConfig    `yaml:"respawn"`
	Offline    OfflineConfig    `yaml:"offline"`
	Combat     CombatConfig     `yaml:"combat"`
	PK         PKConfig         `yaml:"pk"`
	Guild      GuildConfig      `yaml:"guild"`
	LLM        GameLLMConfig    `yaml:"llm"`
}

type LevelConfig struct {
	MaxLevel   int    `yaml:"max_level"`
	ExpFormula string `yaml:"exp_formula"`
	BaseExp    int    `yaml:"base_exp"`
}

type AttributesConfig struct {
	HPPerLevel      int `yaml:"hp_per_level"`
	MPPerLevel      int `yaml:"mp_per_level"`
	AttackPerLevel  int `yaml:"attack_per_level"`
	DefensePerLevel int `yaml:"defense_per_level"`
}

type RespawnConfig struct {
	Location  string  `yaml:"location"`
	HPPercent float64 `yaml:"hp_percent"`
	MPPercent float64 `yaml:"mp_percent"`
}

type OfflineConfig struct {
	StandbyDuration int `yaml:"standby_duration"`
}

type CombatConfig struct {
	Type          string              `yaml:"type"`
	MaxRounds     int                 `yaml:"max_rounds"`
	FleeChance    float64             `yaml:"flee_chance"`
	DamageFormula DamageFormulaConfig `yaml:"damage_formula"`
	Rewards       CombatRewardsConfig `yaml:"rewards"`
}

type DamageFormulaConfig struct {
	Base           string  `yaml:"base"`
	Variance       float64 `yaml:"variance"`
	CritChance     float64 `yaml:"crit_chance"`
	CritMultiplier float64 `yaml:"crit_multiplier"`
}

type CombatRewardsConfig struct {
	ExpFormula  string `yaml:"exp_formula"`
	GoldFormula string `yaml:"gold_formula"`
}

type PKConfig struct {
	Enabled        bool     `yaml:"enabled"`
	RequireConsent bool     `yaml:"require_consent"`
	LevelDiffLimit int      `yaml:"level_diff_limit"`
	SafeZones      []string `yaml:"safe_zones"`
}

type GuildConfig struct {
	Enabled       bool `yaml:"enabled"`
	CreateLevel   int  `yaml:"create_level"`
	CreateCost    int  `yaml:"create_cost"`
	MaxMembers    int  `yaml:"max_members"`
	MaxNameLength int  `yaml:"max_name_length"`
}

type GameLLMConfig struct {
	Enabled          bool            `yaml:"enabled"`
	Timeout          int             `yaml:"timeout"`
	MaxContextLength int             `yaml:"max_context_length"`
	Scenarios        map[string]bool `yaml:"scenarios"`
}

type FactionConfig struct {
	ID           string              `yaml:"id"`
	Name         string              `yaml:"name"`
	Description  string              `yaml:"description"`
	Alignment    string              `yaml:"alignment"`
	Reputation   int                 `yaml:"reputation"`
	Requirements FactionRequirements `yaml:"requirements"`
	Skills       []FactionSkill      `yaml:"skills"`
	Headquarters string              `yaml:"headquarters"`
	Relations    map[string]int      `yaml:"relations"`
}

type FactionRequirements struct {
	MinLevel          int      `yaml:"min_level"`
	MaxEvilReputation int      `yaml:"max_evil_reputation"`
	Quests            []string `yaml:"quests"`
}

type FactionSkill struct {
	ID            string `yaml:"id"`
	Name          string `yaml:"name"`
	LevelRequired int    `yaml:"level_required"`
	Description   string `yaml:"description"`
}

type LocationConfig struct {
	ID          string              `yaml:"id"`
	Name        string              `yaml:"name"`
	Description string              `yaml:"description"`
	Type        string              `yaml:"type"`
	Exits       map[string]ExitInfo `yaml:"exits"`
	Features    []string            `yaml:"features"`
	NPCs        []string            `yaml:"npcs"`
	Mobs        []MobInfo           `yaml:"mobs"`
}

type ExitInfo struct {
	Target      string `yaml:"target"`
	Description string `yaml:"description"`
}

type MobInfo struct {
	ID          string `yaml:"id"`
	Name        string `yaml:"name"`
	Level       int    `yaml:"level"`
	RespawnTime int    `yaml:"respawn_time"`
}

type NPCConfig struct {
	ID          string         `yaml:"id"`
	Name        string         `yaml:"name"`
	Title       string         `yaml:"title"`
	Description string         `yaml:"description"`
	Level       int            `yaml:"level"`
	HP          int            `yaml:"hp"`
	Faction     string         `yaml:"faction"`
	Location    string         `yaml:"location"`
	Dialogue    NPCDialogue    `yaml:"dialogue"`
	Functions   []string       `yaml:"functions"`
	IsKeyNPC    bool           `yaml:"is_key_npc"`
	Personality NPCPersonality `yaml:"personality"`
	Shop        *NPCShop       `yaml:"shop"`
}

type NPCDialogue struct {
	Greetings []string                 `yaml:"greetings"`
	Topics    map[string][]string      `yaml:"topics"`
	Quests    map[string]QuestDialogue `yaml:"quests"`
}

type QuestDialogue struct {
	Start    string `yaml:"start"`
	Progress string `yaml:"progress"`
	Complete string `yaml:"complete"`
}

type NPCPersonality struct {
	Traits      []string `yaml:"traits"`
	Background  string   `yaml:"background"`
	SpeechStyle string   `yaml:"speech_style"`
}

type NPCShop struct {
	Items []ShopItem `yaml:"items"`
}

type ShopItem struct {
	ID          string `yaml:"id"`
	Price       int    `yaml:"price"`
	Stock       int    `yaml:"stock"`
	RestockTime int    `yaml:"restock_time"`
}

type ItemConfig struct {
	ID           string            `yaml:"id"`
	Name         string            `yaml:"name"`
	Description  string            `yaml:"description"`
	Type         string            `yaml:"type"`
	Attributes   map[string]int    `yaml:"attributes"`
	Effects      []ItemEffect      `yaml:"effects"`
	Stackable    bool              `yaml:"stackable"`
	MaxStack     int               `yaml:"max_stack"`
	Equipment    *ItemEquipment    `yaml:"equipment"`
	Requirements *ItemRequirements `yaml:"requirements"`
	QuestBind    string            `yaml:"quest_bind"`
	SetBonus     *SetBonusConfig   `yaml:"set_bonus"`
}

type ItemEffect struct {
	Type  string `yaml:"type"`
	Value int    `yaml:"value"`
}

type ItemEquipment struct {
	Slot string `yaml:"slot"`
}

type ItemRequirements struct {
	Level   int    `yaml:"level"`
	Faction string `yaml:"faction"`
}

type SetBonusConfig struct {
	Set          string         `yaml:"set"`
	PiecesNeeded int            `yaml:"pieces_needed"`
	Bonus        map[string]int `yaml:"bonus"`
}

type QuestConfig struct {
	ID             string               `yaml:"id"`
	Name           string               `yaml:"name"`
	Description    string               `yaml:"description"`
	Prerequisites  QuestPrerequisites   `yaml:"prerequisites"`
	Stages         []QuestStage         `yaml:"stages"`
	Rewards        QuestRewards         `yaml:"rewards"`
	FailConditions []QuestFailCondition `yaml:"fail_conditions"`
	TimeLimit      int                  `yaml:"time_limit"`
	Repeatable     bool                 `yaml:"repeatable"`
}

type QuestPrerequisites struct {
	Level     map[string]int `yaml:"level"`
	Completed []string       `yaml:"completed"`
	Factions  []string       `yaml:"factions"`
}

type QuestStage struct {
	ID          string           `yaml:"id"`
	Name        string           `yaml:"name"`
	Description string           `yaml:"description"`
	Type        string           `yaml:"type"`
	Conditions  []StageCondition `yaml:"conditions"`
	Actions     []StageAction    `yaml:"actions"`
	NextStage   string           `yaml:"next_stage"`
}

type StageCondition struct {
	Type       string `yaml:"type"`
	NPCID      string `yaml:"npc_id"`
	LocationID string `yaml:"location_id"`
	Target     string `yaml:"target"`
	Count      int    `yaml:"count"`
	ItemID     string `yaml:"item_id"`
	Flag       string `yaml:"flag"`
	Value      bool   `yaml:"value"`
}

type StageAction struct {
	Type      string `yaml:"type"`
	NPCID     string `yaml:"npc_id"`
	Text      string `yaml:"text"`
	Target    string `yaml:"target"`
	Narrative string `yaml:"narrative"`
}

type QuestRewards struct {
	Exp        int               `yaml:"exp"`
	Gold       int               `yaml:"gold"`
	Items      []QuestRewardItem `yaml:"items"`
	Reputation map[string]int    `yaml:"reputation"`
}

type QuestRewardItem struct {
	ID       string `yaml:"id"`
	Quantity int    `yaml:"quantity"`
}

type QuestFailCondition struct {
	Type       string `yaml:"type"`
	NPCID      string `yaml:"npc_id"`
	LocationID string `yaml:"location_id"`
	Target     string `yaml:"target"`
	ItemID     string `yaml:"item_id"`
	Count      int    `yaml:"count"`
	Flag       string `yaml:"flag"`
	Value      bool   `yaml:"value"`
}

func LoadWorldConfig(worldPath string) (*WorldConfig, error) {
	cfg := &WorldConfig{}

	type GameWrapper struct {
		Game GameConfig `yaml:"game"`
	}

	gamePath := filepath.Join(worldPath, "config", "game.yaml")
	var gameWrapper GameWrapper
	if err := loadYAMLFile(gamePath, &gameWrapper); err != nil {
		return nil, fmt.Errorf("failed to load game.yaml: %w", err)
	}
	cfg.Game = gameWrapper.Game
	fmt.Printf("Loaded game config: Name=%s, Version=%s\n", cfg.Game.Name, cfg.Game.Version)

	type FactionsWrapper struct {
		Factions map[string]FactionConfig `yaml:"factions"`
	}

	factionsPath := filepath.Join(worldPath, "config", "factions.yaml")
	var factionsWrapper FactionsWrapper
	if err := loadYAMLFile(factionsPath, &factionsWrapper); err != nil {
		return nil, fmt.Errorf("failed to load factions.yaml: %w", err)
	}
	cfg.Factions = factionsWrapper.Factions

	type LocationsWrapper struct {
		Locations map[string]LocationConfig `yaml:"locations"`
	}

	locationsPath := filepath.Join(worldPath, "config", "locations.yaml")
	var locationsWrapper LocationsWrapper
	if err := loadYAMLFile(locationsPath, &locationsWrapper); err != nil {
		return nil, fmt.Errorf("failed to load locations.yaml: %w", err)
	}
	cfg.Locations = locationsWrapper.Locations

	type NPCsWrapper struct {
		NPCs map[string]NPCConfig `yaml:"npcs"`
	}

	npcsPath := filepath.Join(worldPath, "config", "npcs.yaml")
	var npcsWrapper NPCsWrapper
	if err := loadYAMLFile(npcsPath, &npcsWrapper); err != nil {
		return nil, fmt.Errorf("failed to load npcs.yaml: %w", err)
	}
	cfg.NPCs = npcsWrapper.NPCs

	type ItemsWrapper struct {
		Items map[string]ItemConfig `yaml:"items"`
	}

	itemsPath := filepath.Join(worldPath, "config", "items.yaml")
	var itemsWrapper ItemsWrapper
	if err := loadYAMLFile(itemsPath, &itemsWrapper); err != nil {
		return nil, fmt.Errorf("failed to load items.yaml: %w", err)
	}
	cfg.Items = itemsWrapper.Items

	questFiles, err := filepath.Glob(filepath.Join(worldPath, "quests", "*.yaml"))
	if err != nil {
		return nil, fmt.Errorf("failed to list quest files: %w", err)
	}
	for _, questPath := range questFiles {
		data, err := os.ReadFile(questPath)
		if err != nil {
			return nil, fmt.Errorf("failed to read quest file %s: %w", questPath, err)
		}

		type QuestWrapper struct {
			Quest QuestConfig `yaml:"quest"`
		}
		var wrapper QuestWrapper
		if err := yaml.Unmarshal(data, &wrapper); err != nil {
			return nil, fmt.Errorf("failed to parse quest file %s: %w", questPath, err)
		}
		if strings.TrimSpace(wrapper.Quest.ID) == "" {
			continue
		}
		if cfg.Quests == nil {
			cfg.Quests = make(map[string]QuestConfig)
		}
		cfg.Quests[wrapper.Quest.ID] = wrapper.Quest
	}

	if err := validateWorldConfig(cfg); err != nil {
		return nil, fmt.Errorf("world config validation failed: %w", err)
	}

	return cfg, nil
}

func loadYAMLFile(path string, v interface{}) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(data, v)
}

func validateWorldConfig(cfg *WorldConfig) error {
	if cfg.Game.Name == "" {
		return fmt.Errorf("game name cannot be empty")
	}
	if cfg.Game.Level.MaxLevel <= 0 {
		return fmt.Errorf("max_level must be positive")
	}
	if cfg.Game.Combat.MaxRounds <= 0 {
		return fmt.Errorf("combat max_rounds must be positive")
	}
	if cfg.Game.Guild.MaxMembers <= 0 {
		return fmt.Errorf("guild max_members must be positive")
	}

	for id, loc := range cfg.Locations {
		for dir, exit := range loc.Exits {
			if _, exists := cfg.Locations[exit.Target]; !exists {
				fmt.Printf("Warning: location %s exit %s targets non-existent location %s\n", id, dir, exit.Target)
			}
		}
	}

	return nil
}
