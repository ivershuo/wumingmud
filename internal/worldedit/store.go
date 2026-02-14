package worldedit

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ivershuo/wumingmud/internal/config"
	"gopkg.in/yaml.v3"
)

const workspaceFile = "workspace.yaml"

func (s *Server) workspacePath() string {
	return filepath.Join(s.worldDir, "editor", workspaceFile)
}

func (s *Server) loadWorkspace() (*Workspace, error) {
	path := s.workspacePath()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			ws, err := s.bootstrapWorkspaceFromCurrentWorld()
			if err != nil {
				return nil, err
			}
			if err := s.saveWorkspace(ws); err != nil {
				return nil, err
			}
			return ws, nil
		}
		return nil, err
	}
	var ws Workspace
	if err := yaml.Unmarshal(data, &ws); err != nil {
		return nil, err
	}
	wsPtr := normalizeWorkspace(&ws)
	if err := s.mergeMissingFromCurrentWorld(wsPtr); err != nil {
		return nil, err
	}
	return wsPtr, nil
}

func normalizeWorkspace(ws *Workspace) *Workspace {
	if ws == nil {
		return defaultWorkspace()
	}
	if ws.Version == "" {
		ws.Version = "v1"
	}
	if ws.Assets.Locations == nil {
		ws.Assets.Locations = map[string]config.LocationConfig{}
	}
	if ws.Assets.NPCs == nil {
		ws.Assets.NPCs = map[string]config.NPCConfig{}
	}
	if ws.Assets.Quests == nil {
		ws.Assets.Quests = map[string]config.QuestConfig{}
	}
	if ws.Composition.Locations == nil {
		ws.Composition.Locations = map[string]LocationNode{}
	}
	if ws.Composition.NPCs == nil {
		ws.Composition.NPCs = map[string]NPCNode{}
	}
	if ws.Composition.Quests == nil {
		ws.Composition.Quests = map[string]QuestNode{}
	}
	if ws.Composition.Layout == nil {
		ws.Composition.Layout = map[string]NodeLayout{}
	}
	return ws
}

func (s *Server) saveWorkspace(ws *Workspace) error {
	ws = normalizeWorkspace(ws)
	path := s.workspacePath()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	data, err := yaml.Marshal(ws)
	if err != nil {
		return fmt.Errorf("marshal workspace failed: %w", err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		return fmt.Errorf("write workspace failed: %w", err)
	}
	return nil
}

func (s *Server) bootstrapWorkspaceFromCurrentWorld() (*Workspace, error) {
	base, err := config.LoadWorldConfig(s.worldDir)
	if err != nil {
		return nil, fmt.Errorf("load world config failed: %w", err)
	}
	ws := defaultWorkspace()
	ws.Assets.Locations = cloneLocations(base.Locations)
	ws.Assets.NPCs = cloneNPCs(base.NPCs)
	ws.Assets.Quests = cloneQuests(base.Quests)

	npcQuestRefs := collectNPCQuestRefs(base.Quests)

	for locID, loc := range base.Locations {
		exits := map[string]string{}
		for dir, ex := range loc.Exits {
			exits[strings.ToLower(strings.TrimSpace(dir))] = strings.TrimSpace(ex.Target)
		}
		ws.Composition.Locations[locID] = LocationNode{
			AssetID: locID,
			Exits:   exits,
			NPCs:    append([]string{}, loc.NPCs...),
		}
	}
	for npcID, npc := range base.NPCs {
		ws.Composition.NPCs[npcID] = NPCNode{
			AssetID:  npcID,
			Location: npc.Location,
			QuestIDs: append([]string{}, npcQuestRefs[npcID]...),
		}
	}
	for qid := range base.Quests {
		ws.Composition.Quests[qid] = QuestNode{
			AssetID: qid,
			Enabled: true,
		}
	}
	return ws, nil
}

func (s *Server) mergeMissingFromCurrentWorld(ws *Workspace) error {
	base, err := config.LoadWorldConfig(s.worldDir)
	if err != nil {
		return fmt.Errorf("load world config failed: %w", err)
	}
	npcQuestRefs := collectNPCQuestRefs(base.Quests)

	changed := false
	for id, loc := range base.Locations {
		if _, ok := ws.Assets.Locations[id]; !ok {
			ws.Assets.Locations[id] = loc
			changed = true
		}
		if _, ok := ws.Composition.Locations[id]; !ok {
			exits := map[string]string{}
			for dir, ex := range loc.Exits {
				exits[strings.ToLower(strings.TrimSpace(dir))] = strings.TrimSpace(ex.Target)
			}
			ws.Composition.Locations[id] = LocationNode{
				AssetID: id,
				Exits:   exits,
				NPCs:    append([]string{}, loc.NPCs...),
			}
			changed = true
		}
	}
	for id, npc := range base.NPCs {
		if _, ok := ws.Assets.NPCs[id]; !ok {
			ws.Assets.NPCs[id] = npc
			changed = true
		}
		if _, ok := ws.Composition.NPCs[id]; !ok {
			ws.Composition.NPCs[id] = NPCNode{
				AssetID:  id,
				Location: npc.Location,
				QuestIDs: append([]string{}, npcQuestRefs[id]...),
			}
			changed = true
		}
	}
	for qid, q := range base.Quests {
		if _, ok := ws.Assets.Quests[qid]; !ok {
			ws.Assets.Quests[qid] = q
			changed = true
		}
		if _, ok := ws.Composition.Quests[qid]; !ok {
			ws.Composition.Quests[qid] = QuestNode{AssetID: qid, Enabled: true}
			changed = true
		}
	}
	if changed {
		return s.saveWorkspace(ws)
	}
	return nil
}

func collectNPCQuestRefs(quests map[string]config.QuestConfig) map[string][]string {
	out := map[string][]string{}
	for qid, q := range quests {
		seen := map[string]bool{}
		for _, st := range q.Stages {
			for _, c := range st.Conditions {
				if strings.TrimSpace(c.NPCID) != "" {
					seen[c.NPCID] = true
				}
			}
			for _, a := range st.Actions {
				if strings.TrimSpace(a.NPCID) != "" {
					seen[a.NPCID] = true
				}
			}
		}
		for _, fc := range q.FailConditions {
			if strings.TrimSpace(fc.NPCID) != "" {
				seen[fc.NPCID] = true
			}
		}
		for npc := range seen {
			out[npc] = append(out[npc], qid)
		}
	}
	for npc := range out {
		sort.Strings(out[npc])
	}
	return out
}

func cloneLocations(in map[string]config.LocationConfig) map[string]config.LocationConfig {
	out := make(map[string]config.LocationConfig, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneNPCs(in map[string]config.NPCConfig) map[string]config.NPCConfig {
	out := make(map[string]config.NPCConfig, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneQuests(in map[string]config.QuestConfig) map[string]config.QuestConfig {
	out := make(map[string]config.QuestConfig, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
