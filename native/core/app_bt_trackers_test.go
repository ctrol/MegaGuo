package core

import (
	"strconv"
	"strings"
	"testing"
)

func TestBTUserTrackerParsing(t *testing.T) {
	raw := strings.Join([]string{
		"",
		"# 自定义公共 tracker",
		"udp://5.255.124.190:6969/announce",
		"http://bttracker.debian.org:6969/announce",
		"udp://5.255.124.190:6969/announce",
		"  ",
	}, "\n")
	lines, err := btUserTrackerLines(raw)
	if err != nil {
		t.Fatalf("btUserTrackerLines: %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("应清洗并去重为 2 条，got %v", lines)
	}
	if got := normalizeBTTrackers(raw); got != strings.Join(lines, "\n") {
		t.Fatalf("normalizeBTTrackers = %q", got)
	}
	tiers := btUserTrackerTiers(raw)
	if len(tiers) != 1 || len(tiers[0]) != 2 {
		t.Fatalf("btUserTrackerTiers = %v", tiers)
	}
}

func TestBTUserTrackerValidation(t *testing.T) {
	for _, invalid := range []string{
		"ftp://tracker.example.com/announce",
		"udp://",
		"not-a-url",
		strings.Repeat("udp://a.b:6969/announce/", 30),
	} {
		if err := validateBTTrackers(invalid); err == nil {
			t.Fatalf("应拒绝无效 tracker：%q", invalid)
		}
	}
	var many []string
	for i := 0; i < btMaxUserTrackers+1; i++ {
		many = append(many, "udp://tracker.example.com:6969/announce?id="+strconv.Itoa(i))
	}
	if err := validateBTTrackers(strings.Join(many, "\n")); err == nil {
		t.Fatal("超过 50 条应拒绝")
	}
}

func TestBTUserTrackerHotReload(t *testing.T) {
	engine, err := newNativeBTEngine(t.TempDir(), nil, nil)
	if err != nil {
		t.Fatalf("newNativeBTEngine: %v", err)
	}
	defer engine.Close()
	native := engine.(*nativeBTEngine)
	if len(native.allTrackerTiers()) != len(btExtraTrackers) {
		t.Fatal("默认只包含内置 tracker")
	}
	native.SetExtraTrackers(btUserTrackerTiers("udp://5.255.124.190:6969/announce"))
	if len(native.allTrackerTiers()) != len(btExtraTrackers)+1 {
		t.Fatal("热更新后应包含自定义 tracker")
	}
	native.SetExtraTrackers(nil)
	if len(native.allTrackerTiers()) != len(btExtraTrackers) {
		t.Fatal("清空自定义 tracker 后应恢复内置列表")
	}
}
