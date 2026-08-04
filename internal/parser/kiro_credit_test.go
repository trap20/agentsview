package parser

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/agentsview/internal/money"
)

func TestParseKiroSidecarUsage_PerTurnCredits(t *testing.T) {
	// Sample B shape from public fixtures: two turns, 0.04 + 0.06 credits.
	data := []byte(`{
		"session_id": "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
		"session_state": {
			"rts_model_state": {
				"model_info": { "model_id": "claude-sonnet-4" }
			},
			"conversation_metadata": {
				"user_turn_metadatas": [
					{
						"end_timestamp": "2026-01-01T00:00:30Z",
						"metering_usage": [{ "value": 0.04, "unit": "credit" }]
					},
					{
						"end_timestamp": "2026-01-01T00:01:30Z",
						"metering_usage": [{ "value": 0.06, "unit": "credit" }]
					}
				]
			}
		}
	}`)
	usage := parseKiroSidecarUsage(data)
	assert.Equal(t, "claude-sonnet-4", usage.Model)
	require.Len(t, usage.Turns, 2)
	assert.InDelta(t, 0.04, usage.Turns[0].Credits, 1e-9)
	assert.Equal(t, "2026-01-01T00:00:30Z", usage.Turns[0].OccurredAt)
	assert.InDelta(t, 0.06, usage.Turns[1].Credits, 1e-9)
}

func TestParseKiroSidecarUsage_SumsMultiLineMetering(t *testing.T) {
	// Sample A: one turn, two credit lines 0.05 + 0.08 = 0.13.
	data := []byte(`{
		"session_state": {
			"rts_model_state": {
				"model_info": { "model_name": "auto" }
			},
			"conversation_metadata": {
				"user_turn_metadatas": [
					{
						"end_timestamp": "2026-01-01T00:00:30Z",
						"metering_usage": [
							{ "value": 0.05, "unit": "credit" },
							{ "value": 0.08, "unit": "credit" }
						]
					}
				]
			}
		}
	}`)
	usage := parseKiroSidecarUsage(data)
	assert.Equal(t, "kiro", usage.Model, "auto normalizes to kiro placeholder")
	require.Len(t, usage.Turns, 1)
	assert.InDelta(t, 0.13, usage.Turns[0].Credits, 1e-9)
}

func TestParseKiroSidecarUsage_EmptyMeteringSkipped(t *testing.T) {
	data := []byte(`{
		"session_state": {
			"conversation_metadata": {
				"user_turn_metadatas": [
					{
						"end_timestamp": "2026-01-01T00:00:30Z",
						"metering_usage": []
					}
				]
			}
		}
	}`)
	usage := parseKiroSidecarUsage(data)
	require.Len(t, usage.Turns, 1)
	assert.Equal(t, 0.0, usage.Turns[0].Credits)
}

func TestKiroCostFromCredits(t *testing.T) {
	// 1 credit = $0.02 = 20_000 microdollars.
	assert.Equal(t, int64(20_000), kiroCostFromCredits(1).Microdollars)
	assert.Equal(t, int64(2_600), kiroCostFromCredits(0.13).Microdollars)
	assert.Equal(t, int64(0), kiroCostFromCredits(0).Microdollars)
}

func TestKiroCreditUsageEvents_MatchesPromptOrdinals(t *testing.T) {
	usage := kiroSidecarUsage{
		Model: "claude-sonnet-4",
		Turns: []kiroTurnMetering{
			{Credits: 0.04, OccurredAt: "2026-01-01T00:00:30Z"},
			{Credits: 0.06, OccurredAt: "2026-01-01T00:01:30Z"},
			{Credits: 0}, // empty metering: no event
		},
	}
	// Two prompts at ordinals 0 and 3; third metadata has no matching prompt.
	events := kiroCreditUsageEvents(
		"kiro:sess",
		[]int{0, 3},
		usage,
	)
	require.Len(t, events, 2)
	require.NotNil(t, events[0].MessageOrdinal)
	assert.Equal(t, 0, *events[0].MessageOrdinal)
	assert.Equal(t, kiroMeteringSource, events[0].Source)
	assert.Equal(t, kiroReportedCostSource, events[0].CostSource)
	assert.Equal(t, "exact", events[0].CostStatus)
	require.NotNil(t, events[0].Cost)
	assert.Equal(t, money.Money{Microdollars: 800}, *events[0].Cost) // 0.04 * 20000
	assert.Equal(t, "2026-01-01T00:00:30Z", events[0].OccurredAt)
	assert.Equal(t, "kiro-credits:kiro:sess:0", events[0].DedupKey)

	require.NotNil(t, events[1].MessageOrdinal)
	assert.Equal(t, 3, *events[1].MessageOrdinal)
	require.NotNil(t, events[1].Cost)
	assert.Equal(t, money.Money{Microdollars: 1200}, *events[1].Cost) // 0.06 * 20000
}

func TestParseLegacyKiroSession_EmitsCreditUsageEvents(t *testing.T) {
	root := t.TempDir()
	sessionID := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	jsonlPath := filepath.Join(root, sessionID+".jsonl")
	writeSourceFile(t, jsonlPath,
		`{"kind":"Prompt","data":{"content":[{"kind":"text","data":"first"}]}}`+"\n"+
			`{"kind":"AssistantMessage","data":{"content":[{"kind":"text","data":"a1"}]}}`+"\n"+
			`{"kind":"Prompt","data":{"content":[{"kind":"text","data":"second"}]}}`+"\n"+
			`{"kind":"AssistantMessage","data":{"content":[{"kind":"text","data":"a2"}]}}`+"\n",
	)
	writeSourceFile(t, filepath.Join(root, sessionID+".json"), `{
		"session_id": "`+sessionID+`",
		"cwd": "/tmp/kiro-project",
		"created_at": "2026-01-01T00:00:00Z",
		"updated_at": "2026-01-01T00:02:00Z",
		"session_state": {
			"rts_model_state": {
				"model_info": { "model_id": "claude-sonnet-4" }
			},
			"conversation_metadata": {
				"user_turn_metadatas": [
					{
						"end_timestamp": "2026-01-01T00:00:30Z",
						"metering_usage": [{ "value": 0.04, "unit": "credit" }]
					},
					{
						"end_timestamp": "2026-01-01T00:01:30Z",
						"metering_usage": [{ "value": 0.06, "unit": "credit" }]
					}
				]
			}
		}
	}`)

	provider, ok := NewProvider(AgentKiro, ProviderConfig{
		Roots:   []string{root},
		Machine: "devbox",
	})
	require.True(t, ok)
	source, ok, err := provider.FindSource(context.Background(), FindSourceRequest{
		RawSessionID: sessionID,
	})
	require.NoError(t, err)
	require.True(t, ok)

	outcome, err := provider.Parse(context.Background(), ParseRequest{Source: source})
	require.NoError(t, err)
	require.Len(t, outcome.Results, 1)
	result := outcome.Results[0].Result
	require.Len(t, result.UsageEvents, 2)

	var total money.Money
	for _, ev := range result.UsageEvents {
		require.NotNil(t, ev.Cost)
		assert.Equal(t, kiroReportedCostSource, ev.CostSource)
		assert.Equal(t, "claude-sonnet-4", ev.Model)
		sum, err := money.Add(total, *ev.Cost)
		require.NoError(t, err)
		total = sum
	}
	// 0.10 credits * $0.02 = $0.002
	assert.Equal(t, money.Money{Microdollars: 2000}, total)
	require.NotNil(t, result.UsageEvents[0].MessageOrdinal)
	assert.Equal(t, 0, *result.UsageEvents[0].MessageOrdinal)
	require.NotNil(t, result.UsageEvents[1].MessageOrdinal)
	assert.Equal(t, 2, *result.UsageEvents[1].MessageOrdinal)
}

func TestKiroProviderWatchesCompanionJSON(t *testing.T) {
	root := t.TempDir()
	sessionID := "cccccccc-cccc-cccc-cccc-cccccccccccc"
	jsonlPath := filepath.Join(root, sessionID+".jsonl")
	writeSourceFile(t, jsonlPath, kiroProviderJSONLFixture("hello"))
	metaPath := filepath.Join(root, sessionID+".json")
	writeSourceFile(t, metaPath, kiroProviderMetaFixture(sessionID, "/tmp/proj"))

	provider, ok := NewProvider(AgentKiro, ProviderConfig{Roots: []string{root}})
	require.True(t, ok)

	plan, err := provider.WatchPlan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Roots, 1)
	assert.Contains(t, plan.Roots[0].IncludeGlobs, "*.json")

	changed, err := provider.SourcesForChangedPath(
		context.Background(),
		ChangedPathRequest{Path: metaPath, EventKind: "write", WatchRoot: root},
	)
	require.NoError(t, err)
	require.Len(t, changed, 1)
	assert.Equal(t, jsonlPath, changed[0].DisplayPath)
}

func TestKiroProviderFingerprintIncludesCompanionMetering(t *testing.T) {
	root := t.TempDir()
	sessionID := "dddddddd-dddd-dddd-dddd-dddddddddddd"
	jsonlPath := filepath.Join(root, sessionID+".jsonl")
	writeSourceFile(t, jsonlPath, kiroProviderJSONLFixture("hello"))
	metaPath := filepath.Join(root, sessionID+".json")
	writeSourceFile(t, metaPath, `{
		"session_id": "`+sessionID+`",
		"cwd": "/tmp/proj",
		"created_at": "2026-01-01T00:00:00Z",
		"updated_at": "2026-01-01T00:01:00Z",
		"session_state": {
			"conversation_metadata": {
				"user_turn_metadatas": [
					{"metering_usage": [{"value": 0.04, "unit": "credit"}]}
				]
			}
		}
	}`)

	provider, ok := NewProvider(AgentKiro, ProviderConfig{Roots: []string{root}})
	require.True(t, ok)
	source, ok, err := provider.FindSource(context.Background(), FindSourceRequest{
		StoredFilePath: jsonlPath,
	})
	require.NoError(t, err)
	require.True(t, ok)

	before, err := provider.Fingerprint(context.Background(), source)
	require.NoError(t, err)
	assert.NotEmpty(t, before.Hash)

	// Update only companion metering; JSONL unchanged.
	time.Sleep(10 * time.Millisecond)
	writeSourceFile(t, metaPath, `{
		"session_id": "`+sessionID+`",
		"cwd": "/tmp/proj",
		"created_at": "2026-01-01T00:00:00Z",
		"updated_at": "2026-01-01T00:02:00Z",
		"session_state": {
			"conversation_metadata": {
				"user_turn_metadatas": [
					{"metering_usage": [{"value": 0.10, "unit": "credit"}]}
				]
			}
		}
	}`)
	// Bump mtime explicitly for platforms with coarse resolution.
	later := time.Now().Add(time.Second)
	require.NoError(t, os.Chtimes(metaPath, later, later))

	after, err := provider.Fingerprint(context.Background(), source)
	require.NoError(t, err)
	assert.NotEqual(t, before.Hash, after.Hash,
		"companion metering change must alter fingerprint")
	assert.GreaterOrEqual(t, after.MTimeNS, before.MTimeNS)
}

func TestKiroLegacyParseStampsCompositeFingerprint(t *testing.T) {
	// Companion metering is folded into Fingerprint. Parse must stamp the
	// composite size/mtime/hash onto Session.File so discovery freshness and
	// dropUnchanged use the same values (not JSONL-only size/mtime).
	root := t.TempDir()
	sessionID := "eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee"
	jsonlPath := filepath.Join(root, sessionID+".jsonl")
	writeSourceFile(t, jsonlPath, kiroProviderJSONLFixture("hello"))
	metaPath := filepath.Join(root, sessionID+".json")
	writeSourceFile(t, metaPath, `{
		"session_id": "`+sessionID+`",
		"cwd": "/tmp/proj",
		"created_at": "2026-01-01T00:00:00Z",
		"updated_at": "2026-01-01T00:01:00Z",
		"session_state": {
			"conversation_metadata": {
				"user_turn_metadatas": [
					{"metering_usage": [{"value": 0.04, "unit": "credit"}]}
				]
			}
		}
	}`)

	jsonlInfo, err := os.Stat(jsonlPath)
	require.NoError(t, err)
	metaInfo, err := os.Stat(metaPath)
	require.NoError(t, err)

	provider, ok := NewProvider(AgentKiro, ProviderConfig{Roots: []string{root}})
	require.True(t, ok)
	source, ok, err := provider.FindSource(context.Background(), FindSourceRequest{
		StoredFilePath: jsonlPath,
	})
	require.NoError(t, err)
	require.True(t, ok)

	fp, err := provider.Fingerprint(context.Background(), source)
	require.NoError(t, err)
	require.NotEmpty(t, fp.Hash)
	// Composite size = JSONL + companion; must exceed JSONL alone.
	assert.Equal(t, jsonlInfo.Size()+metaInfo.Size(), fp.Size)

	outcome, err := provider.Parse(context.Background(), ParseRequest{
		Source:      source,
		Fingerprint: fp,
	})
	require.NoError(t, err)
	require.Len(t, outcome.Results, 1)
	file := outcome.Results[0].Result.Session.File
	assert.Equal(t, fp.Size, file.Size, "must stamp composite fingerprint size")
	assert.Equal(t, fp.MTimeNS, file.Mtime, "must stamp composite fingerprint mtime")
	assert.Equal(t, fp.Hash, file.Hash, "must stamp composite fingerprint hash")
	require.Len(t, outcome.Results[0].Result.UsageEvents, 1)
	assert.Equal(t, int64(800), outcome.Results[0].Result.UsageEvents[0].Cost.Microdollars)

	// After metering-only companion change, parse with the new fingerprint
	// must emit updated usage and stamp the new composite metadata.
	time.Sleep(10 * time.Millisecond)
	writeSourceFile(t, metaPath, `{
		"session_id": "`+sessionID+`",
		"cwd": "/tmp/proj",
		"created_at": "2026-01-01T00:00:00Z",
		"updated_at": "2026-01-01T00:02:00Z",
		"session_state": {
			"conversation_metadata": {
				"user_turn_metadatas": [
					{"metering_usage": [{"value": 0.10, "unit": "credit"}]}
				]
			}
		}
	}`)
	later := time.Now().Add(time.Second)
	require.NoError(t, os.Chtimes(metaPath, later, later))

	fp2, err := provider.Fingerprint(context.Background(), source)
	require.NoError(t, err)
	assert.NotEqual(t, fp.Hash, fp2.Hash)

	outcome2, err := provider.Parse(context.Background(), ParseRequest{
		Source:      source,
		Fingerprint: fp2,
	})
	require.NoError(t, err)
	require.Len(t, outcome2.Results, 1)
	file2 := outcome2.Results[0].Result.Session.File
	assert.Equal(t, fp2.Size, file2.Size)
	assert.Equal(t, fp2.MTimeNS, file2.Mtime)
	assert.Equal(t, fp2.Hash, file2.Hash)
	require.Len(t, outcome2.Results[0].Result.UsageEvents, 1)
	assert.Equal(t, int64(2000), outcome2.Results[0].Result.UsageEvents[0].Cost.Microdollars)
}
