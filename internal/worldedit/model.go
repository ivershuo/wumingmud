package worldedit

import "github.com/ivershuo/wumingmud/internal/config"

type Workspace struct {
	Version     string       `yaml:"version" json:"version"`
	Assets      AssetLibrary `yaml:"assets" json:"assets"`
	Composition Composition  `yaml:"composition" json:"composition"`
}

type AssetLibrary struct {
	Locations map[string]config.LocationConfig `yaml:"locations" json:"locations"`
	NPCs      map[string]config.NPCConfig      `yaml:"npcs" json:"npcs"`
	Quests    map[string]config.QuestConfig    `yaml:"quests" json:"quests"`
}

type Composition struct {
	Locations map[string]LocationNode `yaml:"locations" json:"locations"`
	NPCs      map[string]NPCNode      `yaml:"npcs" json:"npcs"`
	Quests    map[string]QuestNode    `yaml:"quests" json:"quests"`
	Layout    map[string]NodeLayout   `yaml:"layout" json:"layout"`
}

type LocationNode struct {
	AssetID string            `yaml:"asset_id" json:"asset_id"`
	Exits   map[string]string `yaml:"exits" json:"exits"`
	NPCs    []string          `yaml:"npcs" json:"npcs"`
}

type NPCNode struct {
	AssetID  string   `yaml:"asset_id" json:"asset_id"`
	Location string   `yaml:"location" json:"location"`
	QuestIDs []string `yaml:"quest_ids" json:"quest_ids"`
}

type QuestNode struct {
	AssetID string `yaml:"asset_id" json:"asset_id"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
}

type NodeLayout struct {
	X int `yaml:"x" json:"x"`
	Y int `yaml:"y" json:"y"`
}

func defaultWorkspace() *Workspace {
	return &Workspace{
		Version: "v1",
		Assets: AssetLibrary{
			Locations: map[string]config.LocationConfig{},
			NPCs:      map[string]config.NPCConfig{},
			Quests:    map[string]config.QuestConfig{},
		},
		Composition: Composition{
			Locations: map[string]LocationNode{},
			NPCs:      map[string]NPCNode{},
			Quests:    map[string]QuestNode{},
			Layout:    map[string]NodeLayout{},
		},
	}
}
