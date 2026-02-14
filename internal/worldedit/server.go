package worldedit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ivershuo/wumingmud/internal/config"
	"github.com/ivershuo/wumingmud/internal/llm"
	"gopkg.in/yaml.v3"
)

type Server struct {
	worldDir   string
	llmClient  *llm.Client
	llmEnabled bool
}

func NewServer(worldDir string) *Server {
	enabled := false
	provider := strings.TrimSpace(os.Getenv("LLM_PROVIDER"))
	apiKey := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	baseURL := strings.TrimSpace(os.Getenv("LLM_BASE_URL"))
	model := strings.TrimSpace(os.Getenv("LLM_MODEL"))
	timeoutSec, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("LLM_TIMEOUT")))
	maxTokens, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("LLM_MAX_TOKENS")))
	temperature, _ := strconv.ParseFloat(strings.TrimSpace(os.Getenv("LLM_TEMPERATURE")), 64)
	if cfg := config.Get(); cfg != nil {
		enabled = cfg.LLM.Enabled
		if provider == "" {
			provider = cfg.LLM.Provider
		}
		if apiKey == "" {
			apiKey = cfg.LLM.APIKey
		}
		if baseURL == "" {
			baseURL = cfg.LLM.BaseURL
		}
		if model == "" {
			model = cfg.LLM.Model
		}
		if timeoutSec <= 0 {
			timeoutSec = cfg.LLM.Timeout
		}
		if maxTokens <= 0 {
			maxTokens = cfg.LLM.MaxTokens
		}
		if temperature <= 0 {
			temperature = cfg.LLM.Temperature
		}
	} else {
		enabled, _ = strconv.ParseBool(strings.TrimSpace(os.Getenv("LLM_ENABLED")))
	}
	if timeoutSec <= 0 {
		timeoutSec = 20
	}
	if maxTokens <= 0 {
		maxTokens = 1200
	}
	if temperature <= 0 {
		temperature = 0.7
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	if model == "" {
		model = "gpt-4o-mini"
	}
	llmReady := enabled && strings.TrimSpace(apiKey) != ""
	var client *llm.Client
	if llmReady {
		client = llm.NewClient(&llm.Config{
			Enabled:     true,
			Provider:    provider,
			APIKey:      apiKey,
			BaseURL:     baseURL,
			Model:       model,
			Timeout:     time.Duration(timeoutSec) * time.Second,
			MaxTokens:   maxTokens,
			Temperature: temperature,
		})
	}
	return &Server{worldDir: worldDir, llmClient: client, llmEnabled: llmReady}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/workspace", s.handleWorkspace)
	mux.HandleFunc("/api/asset/upsert", s.handleAssetUpsert)
	mux.HandleFunc("/api/asset/delete", s.handleAssetDelete)
	mux.HandleFunc("/api/compose/connect", s.handleConnect)
	mux.HandleFunc("/api/compose/disconnect", s.handleDisconnect)
	mux.HandleFunc("/api/compose/place-npc", s.handlePlaceNPC)
	mux.HandleFunc("/api/compose/bind-quest", s.handleBindQuest)
	mux.HandleFunc("/api/compose/layout", s.handleSaveLayout)
	mux.HandleFunc("/api/validate", s.handleValidate)
	mux.HandleFunc("/api/publish", s.handlePublish)
	mux.HandleFunc("/api/llm/generate", s.handleLLMGenerate)
	return mux
}

type workspaceResponse struct {
	Workspace *Workspace `json:"workspace"`
	Findings  []finding  `json:"findings"`
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(indexHTML))
}

func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg, buildErr := s.buildWorldConfig(ws)
	findings := []finding{}
	if buildErr == nil {
		findings = runChecks(cfg)
	}
	writeJSON(w, http.StatusOK, workspaceResponse{Workspace: ws, Findings: findings})
}

type assetUpsertRequest struct {
	Kind  string          `json:"kind"`
	ID    string          `json:"id"`
	Asset json.RawMessage `json:"asset"`
}

func (s *Server) handleAssetUpsert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req assetUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	req.ID = strings.TrimSpace(req.ID)
	if req.Kind == "" || req.ID == "" {
		http.Error(w, "kind/id required", http.StatusBadRequest)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	switch req.Kind {
	case "location":
		loc, err := decodeLocationAsset(req.Asset, req.ID, "")
		if err != nil {
			http.Error(w, "invalid location asset: "+err.Error(), http.StatusBadRequest)
			return
		}
		ws.Assets.Locations[req.ID] = loc
		if _, ok := ws.Composition.Locations[req.ID]; !ok {
			ws.Composition.Locations[req.ID] = LocationNode{AssetID: req.ID, Exits: map[string]string{}, NPCs: []string{}}
		}
	case "npc":
		npc, err := decodeNPCAsset(req.Asset, req.ID, "")
		if err != nil {
			http.Error(w, "invalid npc asset: "+err.Error(), http.StatusBadRequest)
			return
		}
		ws.Assets.NPCs[req.ID] = npc
		if _, ok := ws.Composition.NPCs[req.ID]; !ok {
			ws.Composition.NPCs[req.ID] = NPCNode{AssetID: req.ID, QuestIDs: []string{}}
		}
	case "quest":
		q, err := decodeQuestAsset(req.Asset, req.ID, "")
		if err != nil {
			http.Error(w, "invalid quest asset: "+err.Error(), http.StatusBadRequest)
			return
		}
		ws.Assets.Quests[req.ID] = q
		if _, ok := ws.Composition.Quests[req.ID]; !ok {
			ws.Composition.Quests[req.ID] = QuestNode{AssetID: req.ID, Enabled: true}
		}
	default:
		http.Error(w, "kind must be location|npc|quest", http.StatusBadRequest)
		return
	}
	if err := s.saveWorkspace(ws); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleAssetDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	kind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if kind == "" || id == "" {
		http.Error(w, "kind/id required", http.StatusBadRequest)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	switch kind {
	case "location":
		delete(ws.Assets.Locations, id)
		delete(ws.Composition.Locations, id)
		for npcID, n := range ws.Composition.NPCs {
			if n.Location == id {
				n.Location = ""
				ws.Composition.NPCs[npcID] = n
			}
		}
	case "npc":
		delete(ws.Assets.NPCs, id)
		delete(ws.Composition.NPCs, id)
		for locID, loc := range ws.Composition.Locations {
			loc.NPCs = removeString(loc.NPCs, id)
			ws.Composition.Locations[locID] = loc
		}
	case "quest":
		delete(ws.Assets.Quests, id)
		delete(ws.Composition.Quests, id)
		for npcID, n := range ws.Composition.NPCs {
			n.QuestIDs = removeString(n.QuestIDs, id)
			ws.Composition.NPCs[npcID] = n
		}
	default:
		http.Error(w, "kind must be location|npc|quest", http.StatusBadRequest)
		return
	}
	if err := s.saveWorkspace(ws); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type connectRequest struct {
	From          string `json:"from"`
	To            string `json:"to"`
	Direction     string `json:"direction"`
	Bidirectional bool   `json:"bidirectional"`
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req connectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	req.From = strings.TrimSpace(req.From)
	req.To = strings.TrimSpace(req.To)
	req.Direction = strings.ToLower(strings.TrimSpace(req.Direction))
	if req.From == "" || req.To == "" || req.Direction == "" || !isValidDirection(req.Direction) {
		http.Error(w, "invalid params", http.StatusBadRequest)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	from, ok := ws.Composition.Locations[req.From]
	if !ok {
		http.Error(w, "from location not in composition", http.StatusBadRequest)
		return
	}
	if _, ok := ws.Composition.Locations[req.To]; !ok {
		http.Error(w, "to location not in composition", http.StatusBadRequest)
		return
	}
	if from.Exits == nil {
		from.Exits = map[string]string{}
	}
	from.Exits[req.Direction] = req.To
	ws.Composition.Locations[req.From] = from
	if req.Bidirectional {
		rev := reverseDir(req.Direction)
		if rev != "" {
			to := ws.Composition.Locations[req.To]
			if to.Exits == nil {
				to.Exits = map[string]string{}
			}
			to.Exits[rev] = req.From
			ws.Composition.Locations[req.To] = to
		}
	}
	if err := s.saveWorkspace(ws); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type disconnectRequest struct {
	From      string `json:"from"`
	Direction string `json:"direction"`
}

func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req disconnectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	req.From = strings.TrimSpace(req.From)
	req.Direction = strings.ToLower(strings.TrimSpace(req.Direction))
	if req.From == "" || req.Direction == "" || !isValidDirection(req.Direction) {
		http.Error(w, "invalid params", http.StatusBadRequest)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	from, ok := ws.Composition.Locations[req.From]
	if !ok {
		http.Error(w, "from location not in composition", http.StatusBadRequest)
		return
	}
	if from.Exits != nil {
		delete(from.Exits, req.Direction)
	}
	ws.Composition.Locations[req.From] = from
	if err := s.saveWorkspace(ws); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type placeNPCRequest struct {
	NPCID      string `json:"npc_id"`
	LocationID string `json:"location_id"`
}

func (s *Server) handlePlaceNPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req placeNPCRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	req.NPCID = strings.TrimSpace(req.NPCID)
	req.LocationID = strings.TrimSpace(req.LocationID)
	if req.NPCID == "" || req.LocationID == "" {
		http.Error(w, "npc_id/location_id required", http.StatusBadRequest)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n, ok := ws.Composition.NPCs[req.NPCID]
	if !ok {
		http.Error(w, "npc not in composition", http.StatusBadRequest)
		return
	}
	if _, ok := ws.Composition.Locations[req.LocationID]; !ok {
		http.Error(w, "location not in composition", http.StatusBadRequest)
		return
	}
	for locID, loc := range ws.Composition.Locations {
		loc.NPCs = removeString(loc.NPCs, req.NPCID)
		ws.Composition.Locations[locID] = loc
	}
	target := ws.Composition.Locations[req.LocationID]
	target.NPCs = appendUnique(target.NPCs, req.NPCID)
	ws.Composition.Locations[req.LocationID] = target
	n.Location = req.LocationID
	ws.Composition.NPCs[req.NPCID] = n
	if err := s.saveWorkspace(ws); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type bindQuestRequest struct {
	NPCID   string `json:"npc_id"`
	QuestID string `json:"quest_id"`
	Bind    bool   `json:"bind"`
}

func (s *Server) handleBindQuest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req bindQuestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	req.NPCID = strings.TrimSpace(req.NPCID)
	req.QuestID = strings.TrimSpace(req.QuestID)
	if req.NPCID == "" || req.QuestID == "" {
		http.Error(w, "npc_id/quest_id required", http.StatusBadRequest)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n, ok := ws.Composition.NPCs[req.NPCID]
	if !ok {
		http.Error(w, "npc not in composition", http.StatusBadRequest)
		return
	}
	if _, ok := ws.Assets.Quests[req.QuestID]; !ok {
		http.Error(w, "quest asset not found", http.StatusBadRequest)
		return
	}
	if req.Bind {
		n.QuestIDs = appendUnique(n.QuestIDs, req.QuestID)
	} else {
		n.QuestIDs = removeString(n.QuestIDs, req.QuestID)
	}
	ws.Composition.NPCs[req.NPCID] = n
	if err := s.saveWorkspace(ws); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type saveLayoutRequest struct {
	LocationID string `json:"location_id"`
	X          int    `json:"x"`
	Y          int    `json:"y"`
}

func (s *Server) handleSaveLayout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req saveLayoutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	req.LocationID = strings.TrimSpace(req.LocationID)
	if req.LocationID == "" {
		http.Error(w, "location_id required", http.StatusBadRequest)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, ok := ws.Composition.Locations[req.LocationID]; !ok {
		http.Error(w, "location not in composition", http.StatusBadRequest)
		return
	}
	ws.Composition.Layout[req.LocationID] = NodeLayout{
		X: maxInt(40, req.X),
		Y: maxInt(40, req.Y),
	}
	if err := s.saveWorkspace(ws); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleValidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg, err := s.buildWorldConfig(ws)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"findings": runChecks(cfg)})
}

func (s *Server) handlePublish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ws, err := s.loadWorkspace()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg, err := s.buildWorldConfig(ws)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	findings := runChecks(cfg)
	errorCount := 0
	for _, f := range findings {
		if f.Level == "error" {
			errorCount++
		}
	}
	if errorCount > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{"status": "blocked", "findings": findings})
		return
	}
	if err := s.writePublished(cfg); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"status": "ok", "findings": findings})
}

type llmGenerateRequest struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
}

func (s *Server) handleLLMGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req llmGenerateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	req.ID = strings.TrimSpace(req.ID)
	if req.Kind == "" || req.ID == "" {
		http.Error(w, "kind/id required", http.StatusBadRequest)
		return
	}
	asset, err := s.generateAsset(req.Kind, req.ID, strings.TrimSpace(req.Prompt))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"asset": asset})
}

func (s *Server) buildWorldConfig(ws *Workspace) (*config.WorldConfig, error) {
	base, err := config.LoadWorldConfig(s.worldDir)
	if err != nil {
		return nil, fmt.Errorf("load base world config failed: %w", err)
	}
	cfg := &config.WorldConfig{
		Game:      base.Game,
		Factions:  base.Factions,
		Items:     base.Items,
		Locations: map[string]config.LocationConfig{},
		NPCs:      map[string]config.NPCConfig{},
		Quests:    map[string]config.QuestConfig{},
	}

	for locID, node := range ws.Composition.Locations {
		locAsset, ok := ws.Assets.Locations[node.AssetID]
		if !ok {
			return nil, fmt.Errorf("location node %s references missing asset %s", locID, node.AssetID)
		}
		loc := locAsset
		loc.ID = locID
		loc.Exits = map[string]config.ExitInfo{}
		for dir, target := range node.Exits {
			loc.Exits[dir] = config.ExitInfo{Target: target}
		}
		loc.NPCs = append([]string{}, node.NPCs...)
		cfg.Locations[locID] = loc
	}

	for npcID, node := range ws.Composition.NPCs {
		nAsset, ok := ws.Assets.NPCs[node.AssetID]
		if !ok {
			return nil, fmt.Errorf("npc node %s references missing asset %s", npcID, node.AssetID)
		}
		n := nAsset
		n.ID = npcID
		n.Location = node.Location
		cfg.NPCs[npcID] = n
	}

	questBindings := map[string][]string{}
	questLocationHint := map[string]string{}
	for npcID, node := range ws.Composition.NPCs {
		for _, qid := range node.QuestIDs {
			questBindings[qid] = appendUnique(questBindings[qid], npcID)
			if node.Location != "" {
				questLocationHint[qid] = node.Location
			}
		}
	}

	for qid, qAsset := range ws.Assets.Quests {
		node, hasNode := ws.Composition.Quests[qid]
		if hasNode && !node.Enabled {
			continue
		}
		q := qAsset
		q.ID = qid
		for _, npcID := range questBindings[qid] {
			loc := questLocationHint[qid]
			q = bindQuestRefs(q, npcID, loc)
		}
		cfg.Quests[qid] = q
	}
	return cfg, nil
}

func bindQuestRefs(q config.QuestConfig, npcID, locationID string) config.QuestConfig {
	for i := range q.Stages {
		for j := range q.Stages[i].Conditions {
			cond := &q.Stages[i].Conditions[j]
			if cond.Type == "npc_dialogue" && strings.TrimSpace(cond.NPCID) == "" {
				cond.NPCID = npcID
			}
			if cond.Type == "location" && strings.TrimSpace(cond.LocationID) == "" && locationID != "" {
				cond.LocationID = locationID
			}
		}
		for j := range q.Stages[i].Actions {
			a := &q.Stages[i].Actions[j]
			if (a.Type == "dialogue" || a.Type == "npc_dialogue") && strings.TrimSpace(a.NPCID) == "" {
				a.NPCID = npcID
			}
		}
	}
	for i := range q.FailConditions {
		fc := &q.FailConditions[i]
		if strings.TrimSpace(fc.NPCID) == "" && (fc.Type == "npc_dialogue" || fc.Type == "combat_win") {
			fc.NPCID = npcID
		}
		if strings.TrimSpace(fc.LocationID) == "" && (fc.Type == "location" || fc.Type == "move") && locationID != "" {
			fc.LocationID = locationID
		}
	}
	return q
}

func (s *Server) writePublished(cfg *config.WorldConfig) error {
	type locationsWrapper struct {
		Locations map[string]config.LocationConfig `yaml:"locations"`
	}
	type npcsWrapper struct {
		NPCs map[string]config.NPCConfig `yaml:"npcs"`
	}
	locPath := filepath.Join(s.worldDir, "config", "locations.yaml")
	npcPath := filepath.Join(s.worldDir, "config", "npcs.yaml")
	if err := saveYAML(locPath, locationsWrapper{Locations: cfg.Locations}); err != nil {
		return err
	}
	if err := saveYAML(npcPath, npcsWrapper{NPCs: cfg.NPCs}); err != nil {
		return err
	}
	questsDir := filepath.Join(s.worldDir, "quests")
	entries, _ := os.ReadDir(questsDir)
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "editor_") && strings.HasSuffix(name, ".yaml") {
			_ = os.Remove(filepath.Join(questsDir, name))
		}
	}
	type questWrapper struct {
		Quest config.QuestConfig `yaml:"quest"`
	}
	ids := make([]string, 0, len(cfg.Quests))
	for id := range cfg.Quests {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		file := filepath.Join(questsDir, "editor_"+id+".yaml")
		if err := saveYAML(file, questWrapper{Quest: cfg.Quests[id]}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) generateAsset(kind, id, prompt string) (interface{}, error) {
	if !s.llmEnabled || s.llmClient == nil {
		return nil, fmt.Errorf("LLM not configured or disabled; check .env and config/server.yaml")
	}
	format := "Return strict JSON object only."
	var schema string
	switch kind {
	case "location":
		schema = `Fields: id,name,description,type,features(array),mobs(array of {id,name,level,respawn_time}),npcs(array, optional). Do not include exits.`
	case "npc":
		schema = `Fields: id,name,title,description,level,hp,faction,dialogue{greetings,topics,quests},functions,is_key_npc,personality{traits,background,speech_style}.`
	case "quest":
		schema = `Fields must match existing quest schema: id,name,description,prerequisites,stages,rewards,fail_conditions,time_limit,repeatable.`
	default:
		return nil, fmt.Errorf("unsupported kind")
	}
	sys := "You are generating structured assets for a wuxia game editor. " + format
	user := fmt.Sprintf("kind=%s\nid=%s\nrequest=%s\n%s", kind, id, prompt, schema)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := s.llmClient.Generate(ctx, []llm.Message{{Role: "system", Content: sys}, {Role: "user", Content: user}})
	if err != nil {
		return nil, err
	}
	out = extractJSONObject(out)
	if out == "" {
		return nil, fmt.Errorf("LLM output has no JSON object")
	}
	switch kind {
	case "location":
		return decodeLocationAsset(json.RawMessage(out), id, prompt)
	case "npc":
		return decodeNPCAsset(json.RawMessage(out), id, prompt)
	case "quest":
		return decodeQuestAsset(json.RawMessage(out), id, prompt)
	default:
		return nil, fmt.Errorf("unsupported kind")
	}
}

func extractJSONObject(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		return ""
	}
	return s[start : end+1]
}

func mergeLocationAsset(id, prompt string, in config.LocationConfig) config.LocationConfig {
	desc := strings.TrimSpace(in.Description)
	if desc == "" {
		desc = strings.TrimSpace(prompt)
	}
	if desc == "" {
		desc = "未命名地点"
	}
	out := config.LocationConfig{
		ID:          id,
		Name:        firstNonEmptyStr(strings.TrimSpace(in.Name), id),
		Description: desc,
		Type:        firstNonEmptyStr(strings.TrimSpace(in.Type), "safe"),
		Features:    append([]string{}, in.Features...),
		NPCs:        append([]string{}, in.NPCs...),
		Mobs:        append([]config.MobInfo{}, in.Mobs...),
		Exits:       map[string]config.ExitInfo{},
	}
	return out
}

func mergeNPCAsset(id, prompt string, in config.NPCConfig) config.NPCConfig {
	desc := strings.TrimSpace(in.Description)
	if desc == "" {
		desc = strings.TrimSpace(prompt)
	}
	if desc == "" {
		desc = "未命名NPC"
	}
	out := config.NPCConfig{
		ID:          id,
		Name:        firstNonEmptyStr(strings.TrimSpace(in.Name), id),
		Title:       in.Title,
		Description: desc,
		Level:       in.Level,
		HP:          in.HP,
		Faction:     in.Faction,
		Location:    in.Location,
		Dialogue:    in.Dialogue,
		Functions:   append([]string{}, in.Functions...),
		IsKeyNPC:    in.IsKeyNPC,
		Personality: in.Personality,
		Shop:        in.Shop,
	}
	if out.Level <= 0 {
		out.Level = 1
	}
	if out.HP <= 0 {
		out.HP = 100
	}
	if out.Dialogue.Greetings == nil {
		out.Dialogue.Greetings = []string{"..."}
	}
	if out.Dialogue.Topics == nil {
		out.Dialogue.Topics = map[string][]string{}
	}
	if out.Dialogue.Quests == nil {
		out.Dialogue.Quests = map[string]config.QuestDialogue{}
	}
	if out.Personality.Traits == nil {
		out.Personality.Traits = []string{}
	}
	return out
}

func mergeQuestAsset(id, prompt string, in config.QuestConfig) config.QuestConfig {
	desc := strings.TrimSpace(in.Description)
	if desc == "" {
		desc = strings.TrimSpace(prompt)
	}
	if desc == "" {
		desc = "未命名任务"
	}
	out := in
	out.ID = id
	out.Name = firstNonEmptyStr(strings.TrimSpace(in.Name), id)
	out.Description = desc
	if out.Prerequisites.Level == nil {
		out.Prerequisites.Level = map[string]int{"min": 1}
	}
	if out.Prerequisites.Completed == nil {
		out.Prerequisites.Completed = []string{}
	}
	if out.Prerequisites.Factions == nil {
		out.Prerequisites.Factions = []string{}
	}
	if out.Stages == nil {
		out.Stages = []config.QuestStage{}
	}
	if out.Rewards.Reputation == nil {
		out.Rewards.Reputation = map[string]int{}
	}
	if out.Rewards.Items == nil {
		out.Rewards.Items = []config.QuestRewardItem{}
	}
	if out.FailConditions == nil {
		out.FailConditions = []config.QuestFailCondition{}
	}
	return out
}

func decodeLocationAsset(raw json.RawMessage, id, prompt string) (config.LocationConfig, error) {
	var loc config.LocationConfig
	if err := json.Unmarshal(raw, &loc); err == nil {
		return mergeLocationAsset(id, prompt, loc), nil
	}
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return config.LocationConfig{}, err
	}
	loc = config.LocationConfig{
		ID:          id,
		Name:        firstNonEmptyStr(asString(m["name"]), id),
		Description: asString(m["description"]),
		Type:        firstNonEmptyStr(asString(m["type"]), "safe"),
		Features:    asStringSlice(m["features"]),
		Mobs:        asMobs(m["mobs"]),
		Exits:       map[string]config.ExitInfo{},
		NPCs:        asNPCRefSlice(m["npcs"]),
	}
	return mergeLocationAsset(id, prompt, loc), nil
}

func decodeNPCAsset(raw json.RawMessage, id, prompt string) (config.NPCConfig, error) {
	var npc config.NPCConfig
	if err := json.Unmarshal(raw, &npc); err == nil {
		return mergeNPCAsset(id, prompt, npc), nil
	}
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return config.NPCConfig{}, err
	}
	d := asMap(m["dialogue"])
	npc = config.NPCConfig{
		ID:          id,
		Name:        firstNonEmptyStr(asString(m["name"]), id),
		Title:       asString(m["title"]),
		Description: asString(m["description"]),
		Level:       asInt(m["level"]),
		HP:          asInt(m["hp"]),
		Faction:     asString(m["faction"]),
		Dialogue: config.NPCDialogue{
			Greetings: asStringSlice(d["greetings"]),
			Topics:    asTopicsMap(d["topics"]),
			Quests:    asQuestDialogueMap(d["quests"]),
		},
		Functions: asStringSlice(m["functions"]),
		IsKeyNPC:  asBool(m["is_key_npc"]),
		Personality: config.NPCPersonality{
			Traits:      asStringSlice(asMap(m["personality"])["traits"]),
			Background:  asString(asMap(m["personality"])["background"]),
			SpeechStyle: asString(asMap(m["personality"])["speech_style"]),
		},
	}
	return mergeNPCAsset(id, prompt, npc), nil
}

func decodeQuestAsset(raw json.RawMessage, id, prompt string) (config.QuestConfig, error) {
	var q config.QuestConfig
	if err := json.Unmarshal(raw, &q); err == nil {
		return mergeQuestAsset(id, prompt, q), nil
	}
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return config.QuestConfig{}, err
	}
	q = config.QuestConfig{
		ID:          id,
		Name:        firstNonEmptyStr(asString(m["name"]), id),
		Description: asString(m["description"]),
		Prerequisites: config.QuestPrerequisites{
			Level:     asIntMap(asMap(m["prerequisites"])["level"]),
			Completed: asStringSlice(asMap(m["prerequisites"])["completed"]),
			Factions:  asStringSlice(asMap(m["prerequisites"])["factions"]),
		},
		Stages:         asQuestStages(m["stages"]),
		Rewards:        asQuestRewards(m["rewards"]),
		FailConditions: asQuestFailConditions(m["fail_conditions"]),
		TimeLimit:      asInt(m["time_limit"]),
		Repeatable:     asBool(m["repeatable"]),
	}
	return mergeQuestAsset(id, prompt, q), nil
}

func asMap(v interface{}) map[string]interface{} {
	if m, ok := v.(map[string]interface{}); ok {
		return m
	}
	return map[string]interface{}{}
}

func asString(v interface{}) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	default:
		return ""
	}
}

func asInt(v interface{}) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	default:
		return 0
	}
}

func asBool(v interface{}) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(t))
		return b
	default:
		return false
	}
}

func asIntMap(v interface{}) map[string]int {
	out := map[string]int{}
	for k, vv := range asMap(v) {
		out[k] = asInt(vv)
	}
	return out
}

func asStringSlice(v interface{}) []string {
	out := []string{}
	switch t := v.(type) {
	case []interface{}:
		for _, item := range t {
			s := asString(item)
			if s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, s := range t {
			s = strings.TrimSpace(s)
			if s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func asNPCRefSlice(v interface{}) []string {
	out := []string{}
	switch t := v.(type) {
	case []interface{}:
		for _, item := range t {
			if m, ok := item.(map[string]interface{}); ok {
				id := asString(m["id"])
				if id != "" {
					out = append(out, id)
				}
				continue
			}
			s := asString(item)
			if s != "" {
				out = append(out, s)
			}
		}
	case []string:
		return asStringSlice(t)
	}
	return out
}

func asMobs(v interface{}) []config.MobInfo {
	out := []config.MobInfo{}
	for _, item := range asSlice(v) {
		m := asMap(item)
		id := asString(m["id"])
		if id == "" {
			continue
		}
		out = append(out, config.MobInfo{
			ID:          id,
			Name:        firstNonEmptyStr(asString(m["name"]), id),
			Level:       maxInt(1, asInt(m["level"])),
			RespawnTime: maxInt(30, asInt(m["respawn_time"])),
		})
	}
	return out
}

func asTopicsMap(v interface{}) map[string][]string {
	out := map[string][]string{}
	if m, ok := v.(map[string]interface{}); ok {
		for k, vv := range m {
			out[k] = asStringSlice(vv)
		}
		return out
	}
	for _, item := range asSlice(v) {
		m := asMap(item)
		topic := asString(m["topic"])
		resp := asString(m["response"])
		if topic != "" && resp != "" {
			out[topic] = append(out[topic], resp)
		}
	}
	return out
}

func asQuestDialogueMap(v interface{}) map[string]config.QuestDialogue {
	out := map[string]config.QuestDialogue{}
	if m, ok := v.(map[string]interface{}); ok {
		for k, vv := range m {
			qm := asMap(vv)
			out[k] = config.QuestDialogue{
				Start:    asString(qm["start"]),
				Progress: asString(qm["progress"]),
				Complete: asString(qm["complete"]),
			}
		}
		return out
	}
	return out
}

func asQuestStages(v interface{}) []config.QuestStage {
	out := []config.QuestStage{}
	for _, item := range asSlice(v) {
		m := asMap(item)
		stage := config.QuestStage{
			ID:          firstNonEmptyStr(asString(m["id"]), "stage_"+strconv.Itoa(len(out)+1)),
			Name:        asString(m["name"]),
			Description: asString(m["description"]),
			Type:        firstNonEmptyStr(asString(m["type"]), "talk"),
			NextStage:   asString(m["next_stage"]),
			Conditions:  []config.StageCondition{},
			Actions:     []config.StageAction{},
		}
		for _, c := range asSlice(m["conditions"]) {
			cm := asMap(c)
			stage.Conditions = append(stage.Conditions, config.StageCondition{
				Type:       asString(cm["type"]),
				NPCID:      asString(cm["npc_id"]),
				LocationID: asString(cm["location_id"]),
				Target:     asString(cm["target"]),
				Count:      asInt(cm["count"]),
				ItemID:     asString(cm["item_id"]),
				Flag:       asString(cm["flag"]),
				Value:      asBool(cm["value"]),
			})
		}
		for _, a := range asSlice(m["actions"]) {
			am := asMap(a)
			stage.Actions = append(stage.Actions, config.StageAction{
				Type:      asString(am["type"]),
				NPCID:     asString(am["npc_id"]),
				Text:      asString(am["text"]),
				Target:    asString(am["target"]),
				Narrative: firstNonEmptyStr(asString(am["narrative"]), asString(am["narrative_start"])),
			})
		}
		// Compatibility for alternate schema: objectives -> conditions
		if len(stage.Conditions) == 0 {
			for _, o := range asSlice(m["objectives"]) {
				om := asMap(o)
				stage.Conditions = append(stage.Conditions, config.StageCondition{
					Type:       normalizeObjectiveType(asString(om["type"])),
					NPCID:      asString(om["target_npc"]),
					LocationID: firstNonEmptyStr(asString(om["target_location"]), asString(om["location"])),
					Target:     asString(om["target"]),
					Count:      asInt(om["count"]),
					ItemID:     asString(om["item_id"]),
				})
			}
		}
		out = append(out, stage)
	}
	return out
}

func normalizeObjectiveType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "deliver_item":
		return "npc_dialogue"
	case "gather_item":
		return "location"
	case "receive_item":
		return "npc_dialogue"
	default:
		return strings.ToLower(strings.TrimSpace(t))
	}
}

func asQuestRewards(v interface{}) config.QuestRewards {
	m := asMap(v)
	out := config.QuestRewards{
		Exp:        asInt(firstNonNil(m["exp"], m["experience"])),
		Gold:       asInt(m["gold"]),
		Items:      []config.QuestRewardItem{},
		Reputation: map[string]int{},
	}
	for _, item := range asSlice(m["items"]) {
		im := asMap(item)
		id := asString(im["id"])
		if id == "" {
			continue
		}
		out.Items = append(out.Items, config.QuestRewardItem{
			ID:       id,
			Quantity: maxInt(1, asInt(firstNonNil(im["quantity"], im["count"]))),
		})
	}
	repRaw := m["reputation"]
	if repRaw == nil {
		repRaw = m["faction_reputation"]
	}
	if repMap, ok := repRaw.(map[string]interface{}); ok {
		for k, vv := range repMap {
			out.Reputation[k] = asInt(vv)
		}
	} else {
		for _, item := range asSlice(repRaw) {
			im := asMap(item)
			f := asString(im["faction"])
			if f != "" {
				out.Reputation[f] = asInt(firstNonNil(im["amount"], im["value"]))
			}
		}
	}
	return out
}

func asQuestFailConditions(v interface{}) []config.QuestFailCondition {
	out := []config.QuestFailCondition{}
	for _, item := range asSlice(v) {
		m := asMap(item)
		out = append(out, config.QuestFailCondition{
			Type:       asString(m["type"]),
			NPCID:      asString(m["npc_id"]),
			LocationID: asString(m["location_id"]),
			Target:     asString(m["target"]),
			ItemID:     asString(m["item_id"]),
			Count:      asInt(m["count"]),
			Flag:       asString(m["flag"]),
			Value:      asBool(m["value"]),
		})
	}
	return out
}

func asSlice(v interface{}) []interface{} {
	if s, ok := v.([]interface{}); ok {
		return s
	}
	return []interface{}{}
}

func firstNonNil(values ...interface{}) interface{} {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func saveYAML(path string, v interface{}) error {
	data, err := yaml.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func isValidDirection(dir string) bool {
	switch dir {
	case "north", "south", "east", "west", "up", "down", "northeast", "northwest", "southeast", "southwest":
		return true
	default:
		return false
	}
}

func reverseDir(dir string) string {
	switch dir {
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
	case "northeast":
		return "southwest"
	case "northwest":
		return "southeast"
	case "southeast":
		return "northwest"
	case "southwest":
		return "northeast"
	default:
		return ""
	}
}

func removeString(items []string, target string) []string {
	out := make([]string, 0, len(items))
	for _, v := range items {
		if v != target {
			out = append(out, v)
		}
	}
	return out
}

func appendUnique(items []string, target string) []string {
	for _, v := range items {
		if v == target {
			return items
		}
	}
	return append(items, target)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

const indexHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>World Editor v2</title>
<style>
:root{--bg:#0b1220;--panel:#121a2a;--line:#243047;--text:#dbeafe;--muted:#93a6c6;--err:#ef4444;--warn:#f59e0b;--accent:#22c55e}
body{margin:0;background:radial-gradient(circle at 20% 0%, #1b2942, var(--bg));color:var(--text);font-family:ui-monospace,Menlo,monospace}
header{display:flex;gap:8px;padding:10px;border-bottom:1px solid var(--line)}
button,input,select,textarea{background:#0f172a;color:var(--text);border:1px solid var(--line);border-radius:8px;padding:8px;box-sizing:border-box}
button{cursor:pointer}
main{display:grid;grid-template-columns:420px 1fr;height:calc(100vh - 52px)}
#left{border-right:1px solid var(--line);overflow:auto;padding:12px}
#right{overflow:auto;padding:12px}
.block{background:var(--panel);border:1px solid var(--line);border-radius:12px;padding:10px;margin-bottom:10px}
label{display:block;font-size:12px;color:var(--muted);margin:6px 0 4px}
textarea{width:100%;min-height:210px;font-family:ui-monospace,Menlo,monospace}
pre{white-space:pre-wrap;background:#0f172a;border:1px solid var(--line);padding:8px;border-radius:8px}
.row{display:grid;grid-template-columns:1fr 1fr;gap:8px}
.small{font-size:12px;color:var(--muted)}
.err{color:#fecaca}.warn{color:#fde68a}
#mapWrap{height:460px;overflow:auto;border:1px solid var(--line);border-radius:10px;background:#0d1423;position:relative}
#mapCanvas{width:1800px;height:1200px;position:relative}
.edge{position:absolute;height:2px;background:#32445f;transform-origin:left center;opacity:.9}
.node{position:absolute;width:180px;min-height:84px;padding:8px;border:1px solid #3b4f71;border-radius:10px;background:#101b2f;cursor:grab;user-select:none}
.node.selected{border-color:var(--accent);box-shadow:0 0 0 1px var(--accent)}
.node .title{font-weight:700}
.node .meta{font-size:12px;color:var(--muted)}
</style>
</head>
<body>
<header>
  <button id="reloadBtn">Reload</button>
  <button id="validateBtn">Validate</button>
  <button id="publishBtn">Publish</button>
  <span class="small">workspace: world/editor/workspace.yaml</span>
</header>
<main>
  <section id="left">
    <div class="block">
      <h3>Asset Library</h3>
      <div class="row">
        <div><label>Kind</label><select id="kind"><option value="location">location</option><option value="npc">npc</option><option value="quest">quest</option></select></div>
        <div><label>ID</label><input id="assetId" placeholder="asset_id" /></div>
      </div>
      <button id="newBtn">New Template</button>
      <button id="llmBtn">Generate by LLM</button>
      <label>Prompt</label>
      <textarea id="llmPrompt" style="min-height:80px"></textarea>
      <label>Asset JSON</label>
      <textarea id="assetJson"></textarea>
      <div class="row"><button id="saveAssetBtn">Save Asset</button><button id="deleteAssetBtn">Delete Asset</button></div>
    </div>
    <div class="block"><h3>Assets List</h3><pre id="assetList"></pre></div>
  </section>
  <section id="right">
    <div class="block">
      <h3>World Map (Realtime Preview)</h3>
      <div id="mapWrap"><div id="mapCanvas"></div></div>
      <div class="small">点击节点会同步到下方表单；拖拽节点会自动保存布局。</div>
    </div>
    <div class="block">
      <h3>World Composition</h3>
      <div class="row">
        <div><label>From Location</label><select id="fromLoc"></select></div>
        <div><label>To Location</label><select id="toLoc"></select></div>
      </div>
      <div class="row">
        <div><label>Direction</label><select id="dir"><option>north</option><option>south</option><option>east</option><option>west</option><option>up</option><option>down</option></select></div>
        <div><label>Bidirectional</label><select id="bi"><option value="true">true</option><option value="false">false</option></select></div>
      </div>
      <button id="connectBtn">Connect Locations</button>
      <label>Current Exits (From Location)</label>
      <pre id="exitList"></pre>
      <hr style="border-color:var(--line)" />
      <div class="row">
        <div><label>NPC</label><select id="npc"></select></div>
        <div><label>Location</label><select id="npcLoc"></select></div>
      </div>
      <button id="placeNpcBtn">Place NPC in Location</button>
      <hr style="border-color:var(--line)" />
      <div class="row">
        <div><label>Bind NPC</label><select id="bindNpc"></select></div>
        <div><label>Quest</label><select id="bindQuest"></select></div>
      </div>
      <div class="row"><button id="bindQuestBtn">Bind Quest</button><button id="unbindQuestBtn">Unbind Quest</button></div>
    </div>
    <div class="block"><h3>Composition Preview</h3><pre id="compositionView"></pre></div>
    <div class="block"><h3>Findings</h3><pre id="findings"></pre></div>
  </section>
</main>
<script>
let ws=null, findings=[], selectedLocID='', dragState=null, saveLayoutTimer=null;
async function api(path, method, body){ const res=await fetch(path,{method:method||'GET',headers:{'content-type':'application/json'},body:body?JSON.stringify(body):undefined}); const text=await res.text(); if(!res.ok) throw new Error(text||('HTTP '+res.status)); return text?JSON.parse(text):{}; }
function j(x){ return JSON.stringify(x,null,2); }
function parseJSON(t){ return JSON.parse(t); }
function clear(el){ while(el.firstChild) el.removeChild(el.firstChild); }
function opt(sel,v,t){ const o=document.createElement('option'); o.value=v; o.textContent=t; sel.appendChild(o); }
function getAssetsByKind(kind){ if(kind==='location') return ws.assets.locations||{}; if(kind==='npc') return ws.assets.npcs||{}; return ws.assets.quests||{}; }
function locationName(id){ const node=(ws.composition.locations||{})[id]||{}; const a=(ws.assets.locations||{})[node.asset_id]||{}; return a.name||id; }
function npcName(id){ const node=(ws.composition.npcs||{})[id]||{}; const a=(ws.assets.npcs||{})[node.asset_id]||{}; return a.name||id; }
function ensureLayout(id, idx){ if(!ws.composition.layout) ws.composition.layout={}; if(!ws.composition.layout[id]) ws.composition.layout[id]={x:80+(idx%6)*230,y:80+Math.floor(idx/6)*160}; return ws.composition.layout[id]; }
function debounceSaveLayout(locationID, x, y){ if(saveLayoutTimer) clearTimeout(saveLayoutTimer); saveLayoutTimer=setTimeout(async()=>{ try{ await api('/api/compose/layout','POST',{location_id:locationID,x:x,y:y}); }catch(e){} },200); }
function renderMap(){
  const canvas=document.getElementById('mapCanvas'); clear(canvas);
  const ids=Object.keys(ws.composition.locations||{}).sort();
  const locMap=ws.composition.locations||{};
  ids.forEach((id,idx)=>ensureLayout(id,idx));
  ids.forEach((id)=>{
    const exits=(locMap[id]&&locMap[id].exits)||{};
    const p1=ws.composition.layout[id];
    Object.keys(exits).forEach((dir)=>{
      const to=exits[dir]; if(!ws.composition.layout[to]) return;
      const p2=ws.composition.layout[to];
      const x1=p1.x+90, y1=p1.y+42, x2=p2.x+90, y2=p2.y+42;
      const dx=x2-x1, dy=y2-y1, len=Math.sqrt(dx*dx+dy*dy), ang=Math.atan2(dy,dx)*180/Math.PI;
      const e=document.createElement('div'); e.className='edge'; e.style.left=x1+'px'; e.style.top=y1+'px'; e.style.width=len+'px'; e.style.transform='rotate('+ang+'deg)';
      e.title=locationName(id)+' --'+dir+'--> '+locationName(to); canvas.appendChild(e);
    });
  });
  ids.forEach((id)=>{
    const p=ws.composition.layout[id];
    const node=locMap[id]||{};
    const asset=ws.assets.locations[node.asset_id]||{};
    const n=document.createElement('div'); n.className='node'+(selectedLocID===id?' selected':''); n.style.left=p.x+'px'; n.style.top=p.y+'px';
    const npcs=(node.npcs||[]).map((nid)=>npcName(nid)).join(', ');
    n.innerHTML='<div class="title">'+(asset.name||id)+'</div><div class="meta">NPC: '+(npcs||'-')+'</div>';
    n.addEventListener('click',()=>{ selectedLocID=id; document.getElementById('fromLoc').value=id; document.getElementById('npcLoc').value=id; renderMap(); });
    n.addEventListener('mousedown',(ev)=>{ dragState={id:id,ox:ev.clientX,oy:ev.clientY,sx:p.x,sy:p.y}; });
    canvas.appendChild(n);
  });
}
window.addEventListener('mousemove',(ev)=>{ if(!dragState||!ws) return; const p=ws.composition.layout[dragState.id]; p.x=dragState.sx+(ev.clientX-dragState.ox); p.y=dragState.sy+(ev.clientY-dragState.oy); renderMap(); debounceSaveLayout(dragState.id,p.x,p.y); });
window.addEventListener('mouseup',()=>{ dragState=null; });
function refreshAssetList(){
  const kind=document.getElementById('kind').value;
  const ids=Object.keys(getAssetsByKind(kind)).sort();
  if(!ids.length){ document.getElementById('assetList').textContent='(empty)'; return; }
  const list=getAssetsByKind(kind);
  document.getElementById('assetList').innerHTML=ids.map((id)=>{
    const name=(list[id]&&list[id].name)||id;
    return '<button data-asset-id="'+id+'">'+name+'</button>';
  }).join(' ');
}
function refreshSelectors(){ const locIDs=Object.keys(ws.composition.locations||{}).sort(); const npcIDs=Object.keys(ws.composition.npcs||{}).sort(); const qIDs=Object.keys(ws.assets.quests||{}).sort();
  ['fromLoc','toLoc','npcLoc'].forEach((id)=>{ const el=document.getElementById(id); clear(el); locIDs.forEach((v)=>opt(el,v,locationName(v))); });
  ['npc','bindNpc'].forEach((id)=>{ const el=document.getElementById(id); clear(el); npcIDs.forEach((v)=>opt(el,v,npcName(v))); });
  const bq=document.getElementById('bindQuest'); clear(bq); qIDs.forEach((v)=>opt(bq,v,(ws.assets.quests[v]&&ws.assets.quests[v].name)||v));
  if(selectedLocID&&locIDs.indexOf(selectedLocID)>=0){ document.getElementById('fromLoc').value=selectedLocID; document.getElementById('npcLoc').value=selectedLocID; }
  document.getElementById('compositionView').textContent=j(ws.composition);
  renderExitList();
}
function renderExitList(){
  const from=document.getElementById('fromLoc').value;
  const loc=(ws.composition.locations||{})[from]||{};
  const exits=loc.exits||{};
  const dirs=Object.keys(exits).sort();
  if(!dirs.length){ document.getElementById('exitList').textContent='(no exits)'; return; }
  document.getElementById('exitList').innerHTML=dirs.map((d)=> d+' -> '+locationName(exits[d])+'  <button data-dir="'+d+'">delete</button>').join('<br/>');
}
async function deleteExit(direction){
  const from=document.getElementById('fromLoc').value;
  await api('/api/compose/disconnect','POST',{from:from,direction:direction});
  await reload();
}
function renderFindings(){ const el=document.getElementById('findings'); if(!findings.length){ el.textContent='No findings'; return; } el.innerHTML=findings.map((f)=>'<span class="'+(f.level==='error'?'err':'warn')+'">['+f.level.toUpperCase()+']</span> '+f.message).join('\n'); }
function templateAsset(kind,id){ if(kind==='location') return {id:id,name:id,description:'',type:'safe',features:[],mobs:[]}; if(kind==='npc') return {id:id,name:id,title:'',description:'',level:1,hp:100,faction:'',dialogue:{greetings:[''],topics:{},quests:{}},functions:[],is_key_npc:false,personality:{traits:[],background:'',speech_style:''}}; return {id:id,name:id,description:'',prerequisites:{level:{min:1},completed:[],factions:[]},stages:[],rewards:{exp:0,gold:0,items:[],reputation:{}},fail_conditions:[],time_limit:0,repeatable:false}; }
function loadSelectedAsset(){ const kind=document.getElementById('kind').value; const id=document.getElementById('assetId').value.trim(); const list=getAssetsByKind(kind); document.getElementById('assetJson').value=id&&list[id]?j(list[id]):j(templateAsset(kind,id||'new_id')); }
async function reload(){ const out=await api('/api/workspace'); ws=out.workspace; findings=out.findings||[]; refreshAssetList(); refreshSelectors(); loadSelectedAsset(); renderFindings(); renderMap(); }
document.getElementById('kind').onchange=()=>{
  const kind=document.getElementById('kind').value;
  document.getElementById('assetId').value='new_'+kind;
  document.getElementById('assetJson').value=j(templateAsset(kind,'new_'+kind));
  refreshAssetList();
};
document.getElementById('assetId').oninput=loadSelectedAsset;
document.getElementById('newBtn').onclick=()=>loadSelectedAsset();
document.getElementById('reloadBtn').onclick=reload;
document.getElementById('saveAssetBtn').onclick=async()=>{
  try{
    const kind=document.getElementById('kind').value;
    const id=document.getElementById('assetId').value.trim();
    if(!id){ alert('id required'); return; }
    const asset=parseJSON(document.getElementById('assetJson').value);
    await api('/api/asset/upsert','POST',{kind:kind,id:id,asset:asset});
    await reload();
    alert('Asset saved');
  }catch(e){ alert('Save failed: '+String(e.message||e)); }
};
document.getElementById('deleteAssetBtn').onclick=async()=>{ const kind=document.getElementById('kind').value; const id=document.getElementById('assetId').value.trim(); if(!id) return; await api('/api/asset/delete?kind='+encodeURIComponent(kind)+'&id='+encodeURIComponent(id),'POST',{}); await reload(); };
document.getElementById('llmBtn').onclick=async()=>{
  try{
    const kind=document.getElementById('kind').value;
    const id=document.getElementById('assetId').value.trim();
    if(!id){ alert('id required'); return; }
    const out=await api('/api/llm/generate','POST',{kind:kind,id:id,prompt:document.getElementById('llmPrompt').value});
    document.getElementById('assetJson').value=j(out.asset);
  }catch(e){ alert('LLM generate failed: '+String(e.message||e)); }
};
document.getElementById('connectBtn').onclick=async()=>{ await api('/api/compose/connect','POST',{from:document.getElementById('fromLoc').value,to:document.getElementById('toLoc').value,direction:document.getElementById('dir').value,bidirectional:document.getElementById('bi').value==='true'}); await reload(); };
document.getElementById('fromLoc').onchange=renderExitList;
document.getElementById('placeNpcBtn').onclick=async()=>{ await api('/api/compose/place-npc','POST',{npc_id:document.getElementById('npc').value,location_id:document.getElementById('npcLoc').value}); await reload(); };
document.getElementById('bindQuestBtn').onclick=async()=>{ await api('/api/compose/bind-quest','POST',{npc_id:document.getElementById('bindNpc').value,quest_id:document.getElementById('bindQuest').value,bind:true}); await reload(); };
document.getElementById('unbindQuestBtn').onclick=async()=>{ await api('/api/compose/bind-quest','POST',{npc_id:document.getElementById('bindNpc').value,quest_id:document.getElementById('bindQuest').value,bind:false}); await reload(); };
document.getElementById('validateBtn').onclick=async()=>{ const out=await api('/api/validate','POST',{}); findings=out.findings||[]; renderFindings(); };
document.getElementById('publishBtn').onclick=async()=>{ try{ const out=await api('/api/publish','POST',{}); findings=out.findings||[]; renderFindings(); alert('Published'); }catch(e){ try{ const x=JSON.parse(String(e.message)); findings=x.findings||[]; renderFindings(); }catch(_){ alert(String(e.message)); } } };
reload().catch((e)=>{ document.getElementById('findings').textContent=String(e); });
document.getElementById('assetList').addEventListener('click',(ev)=>{
  const btn=ev.target.closest('button[data-asset-id]');
  if(!btn) return;
  const id=String(btn.getAttribute('data-asset-id')||'');
  document.getElementById('assetId').value=id;
  loadSelectedAsset();
});
document.getElementById('exitList').addEventListener('click',async (ev)=>{
  const btn=ev.target.closest('button[data-dir]');
  if(!btn) return;
  const dir=String(btn.getAttribute('data-dir')||'').toLowerCase();
  if(!dir) return;
  if(!confirm('Delete exit '+dir+' from '+document.getElementById('fromLoc').value+' ?')) return;
  await deleteExit(dir);
});
</script>
</body>
</html>`
