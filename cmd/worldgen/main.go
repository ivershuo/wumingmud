package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ivershuo/wumingmud/internal/config"
	"github.com/ivershuo/wumingmud/internal/llm"
)

func main() {
	var (
		worldDir string
		kind     string
		count    int
		theme    string
		output   string
		timeout  int
	)

	flag.StringVar(&worldDir, "world-dir", firstNonEmpty(os.Getenv("WORLD_DIR"), "./world"), "world directory")
	flag.StringVar(&kind, "kind", "quest", "one of: quest, location, npc, item, faction")
	flag.IntVar(&count, "count", 3, "how many entries to generate")
	flag.StringVar(&theme, "theme", "中国古代武侠，金庸风格", "theme/style instruction")
	flag.StringVar(&output, "output", "", "output file path")
	flag.IntVar(&timeout, "timeout", 45, "llm timeout in seconds")
	flag.Parse()

	_ = config.LoadDotEnvIfExists(".env")
	llmCfg := loadLLMConfig(timeout)

	if !llmCfg.Enabled {
		fmt.Fprintln(os.Stderr, "world-gen failed: LLM is disabled (set LLM_ENABLED=true)")
		os.Exit(1)
	}
	if strings.TrimSpace(llmCfg.APIKey) == "" {
		fmt.Fprintln(os.Stderr, "world-gen failed: LLM_API_KEY is empty")
		os.Exit(1)
	}

	worldCfg, err := config.LoadWorldConfig(worldDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "world-gen failed: load world config: %v\n", err)
		os.Exit(1)
	}

	if count <= 0 {
		count = 1
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	if !isSupportedKind(kind) {
		fmt.Fprintf(os.Stderr, "world-gen failed: unsupported kind %q\n", kind)
		os.Exit(1)
	}

	client := llm.NewClient(llmCfg)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()

	prompt := buildPrompt(worldCfg, kind, count, theme)
	out, err := client.GenerateWithPrompt(ctx, prompt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "world-gen failed: %v\n", err)
		os.Exit(1)
	}

	content := strings.TrimSpace(stripCodeFence(out))
	if content == "" {
		fmt.Fprintln(os.Stderr, "world-gen failed: empty output")
		os.Exit(1)
	}

	if output == "" {
		ts := time.Now().Format("20060102_150405")
		output = filepath.Join(worldDir, "generated", fmt.Sprintf("%s_%s.yaml", kind, ts))
	}
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "world-gen failed: create output dir: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(output, []byte(content+"\n"), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "world-gen failed: write output: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("world-gen success: %s\n", output)
	fmt.Println("Next step: run ./scripts/world-check.sh")
}

func loadLLMConfig(timeout int) *llm.Config {
	enabled := parseBool(os.Getenv("LLM_ENABLED"), true)
	baseURL := firstNonEmpty(os.Getenv("LLM_BASE_URL"), "https://api.openai.com/v1")
	model := firstNonEmpty(os.Getenv("LLM_MODEL"), "gpt-5.2")
	apiKey := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	maxTokens := parseInt(os.Getenv("LLM_MAX_TOKENS"), 1800)
	temperature := parseFloat(os.Getenv("LLM_TEMPERATURE"), 0.4)

	if envTimeout := parseInt(os.Getenv("LLM_TIMEOUT"), 0); envTimeout > 0 {
		timeout = envTimeout
	}
	if timeout <= 0 {
		timeout = 45
	}

	return &llm.Config{
		Enabled:     enabled,
		Provider:    firstNonEmpty(os.Getenv("LLM_PROVIDER"), "openai"),
		APIKey:      apiKey,
		BaseURL:     strings.TrimRight(baseURL, "/"),
		Model:       model,
		Timeout:     time.Duration(timeout) * time.Second,
		MaxTokens:   maxTokens,
		Temperature: temperature,
	}
}

func buildPrompt(cfg *config.WorldConfig, kind string, count int, theme string) string {
	locIDs := sortedKeys(cfg.Locations)
	npcIDs := sortedKeys(cfg.NPCs)
	itemIDs := sortedKeys(cfg.Items)
	factionIDs := sortedKeys(cfg.Factions)
	questIDs := sortedKeys(cfg.Quests)

	formatHint := map[string]string{
		"location": "Return YAML with top-level key `locations:` and only NEW entries.",
		"npc":      "Return YAML with top-level key `npcs:` and only NEW entries.",
		"item":     "Return YAML with top-level key `items:` and only NEW entries.",
		"faction":  "Return YAML with top-level key `factions:` and only NEW entries.",
		"quest":    "Return YAML as one or more documents, each with top-level key `quest:` (compatible with world/quests/*.yaml).",
	}[kind]

	return fmt.Sprintf(
		"You are generating game world YAML for a Go MUD project.\n"+
			"Rules:\n"+
			"1) Output YAML only, no markdown, no explanations.\n"+
			"2) Keep references valid: location/npc/item/faction/quest IDs must exist or be created in this output.\n"+
			"3) IDs must stay in snake_case ASCII and avoid duplicates with existing IDs.\n"+
			"4) All player-facing text MUST be Chinese (Simplified Chinese), including name/title/description/dialogue/topic text/narrative.\n"+
			"5) Use Chinese wuxia naming for NPCs, locations, factions, quests, and items; avoid English pinyin names in display fields.\n"+
			"6) Style: %s.\n"+
			"7) Generate %d `%s` entries.\n\n"+
			"Schema target:\n%s\n\n"+
			"Existing IDs for reference:\n"+
			"- locations: %s\n"+
			"- npcs: %s\n"+
			"- items: %s\n"+
			"- factions: %s\n"+
			"- quests: %s\n",
		theme,
		count,
		kind,
		formatHint,
		strings.Join(sample(locIDs, 40), ", "),
		strings.Join(sample(npcIDs, 40), ", "),
		strings.Join(sample(itemIDs, 40), ", "),
		strings.Join(sample(factionIDs, 40), ", "),
		strings.Join(sample(questIDs, 40), ", "),
	)
}

func isSupportedKind(kind string) bool {
	switch kind {
	case "quest", "location", "npc", "item", "faction":
		return true
	default:
		return false
	}
}

func stripCodeFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```yaml")
		s = strings.TrimPrefix(s, "```yml")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(s, "```")
	}
	return strings.TrimSpace(s)
}

func sortedKeys[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sortStrings(out)
	return out
}

func sample(values []string, n int) []string {
	if len(values) <= n {
		return values
	}
	return values[:n]
}

func sortStrings(values []string) {
	if len(values) < 2 {
		return
	}
	for i := 0; i < len(values)-1; i++ {
		for j := i + 1; j < len(values); j++ {
			if values[j] < values[i] {
				values[i], values[j] = values[j], values[i]
			}
		}
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func parseBool(raw string, def bool) bool {
	if strings.TrimSpace(raw) == "" {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

func parseInt(raw string, def int) int {
	if strings.TrimSpace(raw) == "" {
		return def
	}
	var out int
	_, err := fmt.Sscanf(strings.TrimSpace(raw), "%d", &out)
	if err != nil {
		return def
	}
	return out
}

func parseFloat(raw string, def float64) float64 {
	if strings.TrimSpace(raw) == "" {
		return def
	}
	var out float64
	_, err := fmt.Sscanf(strings.TrimSpace(raw), "%f", &out)
	if err != nil {
		return def
	}
	return out
}
