package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/ivershuo/wumingmud/internal/config"
	"github.com/ivershuo/wumingmud/internal/storage"
)

type EventType string

const (
	EventPlayerMove  EventType = "player_move"
	EventCombatStart EventType = "combat_start"
	EventCombatEnd   EventType = "combat_end"
	EventQuestUpdate EventType = "quest_update"
	EventGuildCreate EventType = "guild_create"
	EventWorldTick   EventType = "world_tick"
)

type Event struct {
	ID        string
	Type      EventType
	Timestamp time.Time
	Data      map[string]interface{}
}

type EventHandler func(ctx context.Context, event Event) error

type EventBus struct {
	subscribers map[EventType][]EventHandler
	queue       chan Event
	mu          sync.RWMutex
}

func NewEventBus(queueSize int) *EventBus {
	return &EventBus{
		subscribers: make(map[EventType][]EventHandler),
		queue:       make(chan Event, queueSize),
	}
}

func (eb *EventBus) Subscribe(eventType EventType, handler EventHandler) {
	eb.mu.Lock()
	defer eb.mu.Unlock()
	eb.subscribers[eventType] = append(eb.subscribers[eventType], handler)
}

func (eb *EventBus) Publish(event Event) {
	eb.queue <- event
}

func (eb *EventBus) Process(ctx context.Context) {
	for {
		select {
		case event := <-eb.queue:
			eb.mu.RLock()
			handlers := eb.subscribers[event.Type]
			eb.mu.RUnlock()

			for _, handler := range handlers {
				if err := handler(ctx, event); err != nil {
					fmt.Printf("Event handler error: %v\n", err)
				}
			}
		case <-ctx.Done():
			return
		}
	}
}

type FactionState struct {
	ID         string
	Name       string
	Reputation map[string]int
	Power      int
	Stability  int
}

type PlayerState struct {
	ID       string
	Name     string
	Level    int
	Location string
	Status   string
	LastSeen time.Time
}

type NPCState struct {
	ID       string
	Name     string
	Location string
	Status   string
}

type WorldState struct {
	mu sync.RWMutex

	Day           int
	Hour          int
	GlobalTension int
	NarrativeFlux int

	Factions  map[string]*FactionState
	Locations map[string]*LocationState
	Players   map[string]*PlayerState
	NPCs      map[string]*NPCState
	Flags     map[string]bool
}

type LocationState struct {
	ID      string
	Name    string
	Players map[string]bool
	NPCs    map[string]bool
}

func NewWorldState(worldCfg *config.WorldConfig) *WorldState {
	ws := &WorldState{
		Day:           1,
		Hour:          0,
		GlobalTension: 0,
		NarrativeFlux: 0,
		Factions:      make(map[string]*FactionState),
		Locations:     make(map[string]*LocationState),
		Players:       make(map[string]*PlayerState),
		NPCs:          make(map[string]*NPCState),
		Flags:         make(map[string]bool),
	}

	for id, faction := range worldCfg.Factions {
		ws.Factions[id] = &FactionState{
			ID:         faction.ID,
			Name:       faction.Name,
			Reputation: make(map[string]int),
			Power:      100,
			Stability:  100,
		}
	}

	for id, loc := range worldCfg.Locations {
		ws.Locations[id] = &LocationState{
			ID:      id,
			Name:    loc.Name,
			Players: make(map[string]bool),
			NPCs:    make(map[string]bool),
		}

		for _, npcID := range loc.NPCs {
			ws.Locations[id].NPCs[npcID] = true
			ws.NPCs[npcID] = &NPCState{
				ID:       npcID,
				Name:     worldCfg.NPCs[npcID].Name,
				Location: id,
				Status:   "idle",
			}
		}
	}

	return ws
}

func (ws *WorldState) AdvanceTime() {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	ws.Hour++
	if ws.Hour >= 24 {
		ws.Hour = 0
		ws.Day++
	}
}

func (ws *WorldState) GetLocation(locationID string) (*LocationState, bool) {
	ws.mu.RLock()
	defer ws.mu.RUnlock()
	loc, exists := ws.Locations[locationID]
	return loc, exists
}

func (ws *WorldState) AddPlayer(player *storage.Player) {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	if _, exists := ws.Players[player.ID]; !exists {
		ws.Players[player.ID] = &PlayerState{
			ID:       player.ID,
			Name:     player.Name,
			Level:    player.Level,
			Location: player.LocationID,
			Status:   player.Status,
			LastSeen: time.Now(),
		}

		if loc, exists := ws.Locations[player.LocationID]; exists {
			loc.Players[player.ID] = true
		}
	}
}

func (ws *WorldState) UpdatePlayerLocation(playerID, newLocation string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	if player, exists := ws.Players[playerID]; exists {
		if loc, exists := ws.Locations[player.Location]; exists {
			delete(loc.Players, playerID)
		}

		player.Location = newLocation
		player.LastSeen = time.Now()

		if loc, exists := ws.Locations[newLocation]; exists {
			loc.Players[playerID] = true
		}
	}
}

func (ws *WorldState) RemovePlayer(playerID string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	if player, exists := ws.Players[playerID]; exists {
		if loc, exists := ws.Locations[player.Location]; exists {
			delete(loc.Players, playerID)
		}
		delete(ws.Players, playerID)
	}
}

type Engine struct {
	db       *storage.DB
	worldCfg *config.WorldConfig
	repos    *Repositories
	state    *WorldState
	bus      *EventBus
	ctx      context.Context
	cancel   context.CancelFunc
	tickInt  time.Duration
	done     chan struct{}
}

type Repositories struct {
	Player    *storage.PlayerRepository
	Session   *storage.SessionRepository
	Guild     *storage.GuildRepository
	Quest     *storage.QuestRepository
	Inventory *storage.InventoryRepository
	Chat      *storage.ChatRepository
	World     *storage.WorldStateRepository
	Combat    *storage.CombatLogRepository
}

func New(db *storage.DB, worldCfg *config.WorldConfig) *Engine {
	repos := &Repositories{
		Player:    storage.NewPlayerRepository(db),
		Session:   storage.NewSessionRepository(db),
		Guild:     storage.NewGuildRepository(db),
		Quest:     storage.NewQuestRepository(db),
		Inventory: storage.NewInventoryRepository(db),
		Chat:      storage.NewChatRepository(db),
		World:     storage.NewWorldStateRepository(db),
		Combat:    storage.NewCombatLogRepository(db),
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &Engine{
		db:       db,
		worldCfg: worldCfg,
		repos:    repos,
		state:    NewWorldState(worldCfg),
		bus:      NewEventBus(1000),
		ctx:      ctx,
		cancel:   cancel,
		tickInt:  time.Duration(worldCfg.Game.Offline.StandbyDuration) * time.Second,
		done:     make(chan struct{}),
	}
}

func (e *Engine) Run() {
	fmt.Println("Game engine started")
	defer close(e.done)

	if e.tickInt <= 0 {
		e.tickInt = time.Second
	}

	ticker := time.NewTicker(e.tickInt)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			e.processTick()
		case event := <-e.bus.queue:
			e.handleEvent(event)
		case <-e.ctx.Done():
			e.shutdown()
			return
		}
	}
}

func (e *Engine) Stop() {
	e.cancel()
	select {
	case <-e.done:
	case <-time.After(2 * time.Second):
		fmt.Println("Game engine stop timeout")
	}
}

func (e *Engine) GetWorldState() *WorldState {
	return e.state
}

func (e *Engine) GetEventBus() *EventBus {
	return e.bus
}

func (e *Engine) GetRepositories() *Repositories {
	return e.repos
}

func (e *Engine) GetWorldConfig() *config.WorldConfig {
	return e.worldCfg
}

func (e *Engine) processTick() {
	e.state.AdvanceTime()

	e.bus.Publish(Event{
		ID:        uuid.NewString(),
		Type:      EventWorldTick,
		Timestamp: time.Now(),
		Data: map[string]interface{}{
			"day":  e.state.Day,
			"hour": e.state.Hour,
		},
	})

	fmt.Printf("World tick: Day %d, Hour %d\n", e.state.Day, e.state.Hour)
}

func (e *Engine) handleEvent(event Event) {
	fmt.Printf("Handling event: %s\n", event.Type)

	switch event.Type {
	case EventPlayerMove:
		e.handlePlayerMove(event)
	case EventCombatStart:
		e.handleCombatStart(event)
	case EventCombatEnd:
		e.handleCombatEnd(event)
	}
}

func (e *Engine) handlePlayerMove(event Event) {
	playerID, ok := event.Data["player_id"].(string)
	if !ok {
		return
	}

	newLocation, ok := event.Data["new_location"].(string)
	if !ok {
		return
	}

	e.state.UpdatePlayerLocation(playerID, newLocation)
}

func (e *Engine) handleCombatStart(event Event) {
	fmt.Println("Combat started")
}

func (e *Engine) handleCombatEnd(event Event) {
	fmt.Println("Combat ended")
}

func (e *Engine) shutdown() {
	fmt.Println("Game engine shutting down")
}
