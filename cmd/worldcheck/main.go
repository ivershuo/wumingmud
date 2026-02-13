package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/ivershuo/wumingmud/internal/config"
)

type finding struct {
	level   string
	message string
}

func main() {
	var worldDir string
	var strict bool

	flag.StringVar(&worldDir, "world-dir", firstNonEmpty(os.Getenv("WORLD_DIR"), "./world"), "world directory")
	flag.BoolVar(&strict, "strict", false, "treat warnings as errors")
	flag.Parse()

	cfg, err := config.LoadWorldConfig(worldDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "world-check failed: %v\n", err)
		os.Exit(1)
	}

	findings := runChecks(cfg)
	errors := 0
	warnings := 0
	for _, f := range findings {
		switch f.level {
		case "error":
			errors++
			fmt.Printf("ERROR: %s\n", f.message)
		default:
			warnings++
			fmt.Printf("WARN: %s\n", f.message)
		}
	}

	fmt.Printf("\nworld-check summary: %d error(s), %d warning(s)\n", errors, warnings)
	if errors > 0 || (strict && warnings > 0) {
		os.Exit(1)
	}
}

func runChecks(cfg *config.WorldConfig) []finding {
	out := make([]finding, 0)
	out = append(out, checkLocationNPCRefs(cfg)...)
	out = append(out, checkNPCLocationBackRef(cfg)...)
	out = append(out, checkQuestRefs(cfg)...)
	out = append(out, checkSafeZoneConsistency(cfg)...)
	out = append(out, checkReachability(cfg)...)
	return out
}

func checkLocationNPCRefs(cfg *config.WorldConfig) []finding {
	out := make([]finding, 0)
	for locID, loc := range cfg.Locations {
		for _, npcID := range loc.NPCs {
			if _, ok := cfg.NPCs[npcID]; !ok {
				out = append(out, finding{
					level:   "error",
					message: fmt.Sprintf("location %s references missing npc %s", locID, npcID),
				})
			}
		}
	}
	return out
}

func checkNPCLocationBackRef(cfg *config.WorldConfig) []finding {
	out := make([]finding, 0)

	npcInLocations := make(map[string]bool, len(cfg.NPCs))
	for _, loc := range cfg.Locations {
		for _, npcID := range loc.NPCs {
			npcInLocations[npcID] = true
		}
	}

	for npcID, npc := range cfg.NPCs {
		if strings.TrimSpace(npc.Location) != "" {
			if _, ok := cfg.Locations[npc.Location]; !ok {
				out = append(out, finding{
					level:   "error",
					message: fmt.Sprintf("npc %s has invalid location %s", npcID, npc.Location),
				})
				continue
			}
			loc := cfg.Locations[npc.Location]
			found := false
			for _, id := range loc.NPCs {
				if id == npcID {
					found = true
					break
				}
			}
			if !found {
				out = append(out, finding{
					level:   "warn",
					message: fmt.Sprintf("npc %s location=%s but location.npcs does not include it", npcID, npc.Location),
				})
			}
		}
		if !npcInLocations[npcID] {
			out = append(out, finding{
				level:   "warn",
				message: fmt.Sprintf("npc %s is not placed in any location.npcs", npcID),
			})
		}
	}
	return out
}

func checkQuestRefs(cfg *config.WorldConfig) []finding {
	out := make([]finding, 0)

	for questID, q := range cfg.Quests {
		for _, pre := range q.Prerequisites.Completed {
			if strings.TrimSpace(pre) == "" {
				continue
			}
			if _, ok := cfg.Quests[pre]; !ok {
				out = append(out, finding{
					level:   "error",
					message: fmt.Sprintf("quest %s prerequisite.completed references missing quest %s", questID, pre),
				})
			}
		}

		for _, f := range q.Prerequisites.Factions {
			if strings.TrimSpace(f) == "" {
				continue
			}
			if _, ok := cfg.Factions[f]; !ok {
				out = append(out, finding{
					level:   "error",
					message: fmt.Sprintf("quest %s prerequisite.factions references missing faction %s", questID, f),
				})
			}
		}

		for _, st := range q.Stages {
			for _, c := range st.Conditions {
				if strings.TrimSpace(c.NPCID) != "" {
					if _, ok := cfg.NPCs[c.NPCID]; !ok {
						out = append(out, finding{
							level:   "error",
							message: fmt.Sprintf("quest %s stage %s condition references missing npc %s", questID, st.ID, c.NPCID),
						})
					}
				}
				if strings.TrimSpace(c.LocationID) != "" {
					if _, ok := cfg.Locations[c.LocationID]; !ok {
						out = append(out, finding{
							level:   "error",
							message: fmt.Sprintf("quest %s stage %s condition references missing location %s", questID, st.ID, c.LocationID),
						})
					}
				}
			}
			for _, a := range st.Actions {
				if strings.TrimSpace(a.NPCID) != "" {
					if _, ok := cfg.NPCs[a.NPCID]; !ok {
						out = append(out, finding{
							level:   "error",
							message: fmt.Sprintf("quest %s stage %s action references missing npc %s", questID, st.ID, a.NPCID),
						})
					}
				}
			}
			if strings.TrimSpace(st.NextStage) != "" && !hasStage(q, st.NextStage) {
				out = append(out, finding{
					level:   "error",
					message: fmt.Sprintf("quest %s stage %s next_stage references missing stage %s", questID, st.ID, st.NextStage),
				})
			}
		}

		for _, item := range q.Rewards.Items {
			if _, ok := cfg.Items[item.ID]; !ok {
				out = append(out, finding{
					level:   "error",
					message: fmt.Sprintf("quest %s rewards references missing item %s", questID, item.ID),
				})
			}
		}

		for _, fc := range q.FailConditions {
			if strings.TrimSpace(fc.NPCID) != "" {
				if _, ok := cfg.NPCs[fc.NPCID]; !ok {
					out = append(out, finding{
						level:   "error",
						message: fmt.Sprintf("quest %s fail_condition references missing npc %s", questID, fc.NPCID),
					})
				}
			}
			if strings.TrimSpace(fc.LocationID) != "" {
				if _, ok := cfg.Locations[fc.LocationID]; !ok {
					out = append(out, finding{
						level:   "error",
						message: fmt.Sprintf("quest %s fail_condition references missing location %s", questID, fc.LocationID),
					})
				}
			}
			if strings.TrimSpace(fc.ItemID) != "" {
				if _, ok := cfg.Items[fc.ItemID]; !ok {
					out = append(out, finding{
						level:   "error",
						message: fmt.Sprintf("quest %s fail_condition references missing item %s", questID, fc.ItemID),
					})
				}
			}
		}
	}
	return out
}

func checkSafeZoneConsistency(cfg *config.WorldConfig) []finding {
	out := make([]finding, 0)

	safeSet := map[string]bool{}
	for _, id := range cfg.Game.PK.SafeZones {
		safeSet[id] = true
		if _, ok := cfg.Locations[id]; !ok {
			out = append(out, finding{
				level:   "error",
				message: fmt.Sprintf("game.pk.safe_zones references missing location %s", id),
			})
		}
	}

	for locID, loc := range cfg.Locations {
		isSafeType := strings.EqualFold(strings.TrimSpace(loc.Type), "safe")
		if isSafeType && !safeSet[locID] {
			out = append(out, finding{
				level:   "warn",
				message: fmt.Sprintf("location %s type=safe but not included in game.pk.safe_zones", locID),
			})
		}
	}
	return out
}

func checkReachability(cfg *config.WorldConfig) []finding {
	start := strings.TrimSpace(cfg.Game.Respawn.Location)
	if start == "" {
		start = "newbie_village"
	}
	if _, ok := cfg.Locations[start]; !ok {
		return []finding{{
			level:   "error",
			message: fmt.Sprintf("respawn location %s does not exist", start),
		}}
	}

	visited := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ex := range cfg.Locations[cur].Exits {
			if ex.Target == "" || visited[ex.Target] {
				continue
			}
			if _, ok := cfg.Locations[ex.Target]; !ok {
				continue
			}
			visited[ex.Target] = true
			queue = append(queue, ex.Target)
		}
	}

	unreachable := make([]string, 0)
	for id := range cfg.Locations {
		if !visited[id] {
			unreachable = append(unreachable, id)
		}
	}
	sort.Strings(unreachable)
	out := make([]finding, 0, len(unreachable))
	for _, id := range unreachable {
		out = append(out, finding{
			level:   "warn",
			message: fmt.Sprintf("location %s is unreachable from respawn %s", id, start),
		})
	}
	return out
}

func hasStage(q config.QuestConfig, stageID string) bool {
	for _, st := range q.Stages {
		if st.ID == stageID {
			return true
		}
	}
	return false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
