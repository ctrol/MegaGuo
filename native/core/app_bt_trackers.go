package core

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const (
	btMaxUserTrackers    = 50
	btMaxTrackerURLLen   = 512
	btUserTrackerPerTier = 8
)

var btAllowedTrackerSchemes = map[string]bool{
	"udp": true, "http": true, "https": true, "ws": true, "wss": true,
}

// btUserTrackerLines 清洗用户自定义的公共 tracker 文本，支持空行与 # 注释。
func btUserTrackerLines(raw string) ([]string, error) {
	var result []string
	seen := map[string]bool{}
	for index, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		entry := strings.TrimSpace(line)
		if entry == "" || strings.HasPrefix(entry, "#") {
			continue
		}
		if len(entry) > btMaxTrackerURLLen {
			return nil, fmt.Errorf("自定义 Tracker 第 %d 行过长", index+1)
		}
		parsed, err := url.Parse(entry)
		if err != nil || !btAllowedTrackerSchemes[strings.ToLower(parsed.Scheme)] || parsed.Hostname() == "" {
			return nil, fmt.Errorf("自定义 Tracker 第 %d 行无效，需以 udp://、http://、https://、ws:// 或 wss:// 开头", index+1)
		}
		if !seen[entry] {
			seen[entry] = true
			result = append(result, entry)
		}
	}
	if len(result) > btMaxUserTrackers {
		return nil, errors.New("自定义 Tracker 最多 50 条")
	}
	return result, nil
}

func validateBTTrackers(raw string) error {
	_, err := btUserTrackerLines(raw)
	return err
}

func normalizeBTTrackers(raw string) string {
	lines, err := btUserTrackerLines(raw)
	if err != nil {
		return ""
	}
	return strings.Join(lines, "\n")
}

func btUserTrackerTiers(raw string) [][]string {
	lines, err := btUserTrackerLines(raw)
	if err != nil || len(lines) == 0 {
		return nil
	}
	var tiers [][]string
	for start := 0; start < len(lines); start += btUserTrackerPerTier {
		end := min(start+btUserTrackerPerTier, len(lines))
		tiers = append(tiers, lines[start:end])
	}
	return tiers
}
