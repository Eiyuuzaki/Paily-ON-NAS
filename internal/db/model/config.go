package model

import "time"

// Config is the KV store for runtime-configurable system settings.
// GORM will pluralise "Config" to "configs" as the table name.
type Config struct {
	Key   string `gorm:"primaryKey"`
	Value string `gorm:"not null"`
	// Description explains the key and, where it matters, why the default is the
	// number it is. Populated from ConfigDocs on startup.
	Description string
	UpdatedAt   time.Time
}

// FormatConfig stores per-format generator configuration as opaque JSON.
type FormatConfig struct {
	FormatName string `gorm:"primaryKey"`            // "clash" | "singbox" | "base64"
	Config     string `gorm:"not null;default:'{}'"` // JSON, format-specific
	UpdatedAt  time.Time
}

// DefaultConfigs lists the built-in config keys and their default values.
// These are inserted during DB seed if not already present.
var DefaultConfigs = map[string]string{
	"dist_max_nodes":            "200",
	"dead_latency_ms":           "3000",
	"fetch_dead_window_days":    "7",
	"node_dead_window_days":     "4",
	"fetch_history_window_days": "7",
	"score_decay_alpha":         "0.7",
	"score_weight_latency":      "0.7",
	"score_weight_stability":    "0.3",
	"score_weight_speed":        "0.55",
	// Throughput that saturates the speed multiplier, on a log10 scale. 32 MB/s
	// keeps the whole pool (p10 98 kbps .. p90 20 MB/s) on a monotonic curve.
	"score_speed_anchor_kbps":          "32000",
	"score_latency_curve_k":            "0.3",
	"score_jitter_linear_threshold_ms": "200",
	// Latency/jitter normalisation anchors. Rescale these whenever the checker's
	// measurement path changes (e.g. from a connection per sample to keep-alive).
	"score_max_latency_ms": "1500",
	"score_max_jitter_ms":  "400",
	// Jitter aggregation: "median" (outlier-robust, default) or "mean" (old EWMA).
	"score_jitter_aggregate": "median",
	// Grade bands. Tuned 2026-11-17 against 844 live CF nodes after the probing
	// fix flattened the pool: S top ~0.5%, A ~2.7%, B ~32%, C ~56%.
	"grade_s_min": "0.85",
	"grade_a_min": "0.78",
	"grade_b_min": "0.60",
	"grade_c_min": "0.35",
	// Effective latency, kept as a display figure only:
	//   eff = latency + jitter_weight*jitter + fail_share*fail_cost_ms
	// 2x jitter approximates the 97.5th percentile ("delay on a bad moment");
	// a failed probe costs half a probe timeout of expected stall. The letter
	// band itself comes from score via grade_*_min above.
	"grade_jitter_weight":             "2.0",
	"grade_fail_cost_ms":              "3000",
	"node_alive_check_window_minutes": "240",
	"node_alive_sparse_hours":         "24",
	"node_max_stale_hours":            "12",
	"cf_account_min_alive":            "100",
	"check_run_history_days":          "7",
	"check_speed_refresh_hours":       "168", // throughput freshness for needs_speed; 0 = every round
	// How many top-scoring nodes per egress_key are worth a download measurement.
	// Distribution ships roughly one node per group, so measuring deeper than this
	// spends bandwidth on proxies that cannot win a slot. 0 measures every node.
	"check_speed_group_top": "2",
	// Force distributable nodes with no data-path verdict into the probe set, so a
	// sampled-out node cannot sit unverified in a subscription. Score floor as a
	// percentage; 0 disables the rule.
	"check_unverified_min_score_pct":  "70",
	"cleanup_interval_minutes":        "30",
	"default_sponsor_text":            "",
	"node_distribute_filter":          "",
	"node_distribute_filter_hard_ban": "0",
	// Must stay identical to naming.defaultTemplate: the seed is what the
	// naming package reads, and it only falls back to its own constant when
	// this row is missing or empty.
	"node_name_template":           `(unlock_flags != "" ? "[" + unlock_flags + "] " : "") + (node.grade != "" ? node.grade + (node.speed != "" ? " " + node.speed + (node.entry_kind == "relay" ? " R" : "") : "") : node.speed + (node.speed != "" && node.entry_kind == "relay" ? " R" : "")) + (node.grade != "" || node.speed != "" ? " · " : "") + (node.entry_region == "" || node.entry_region == node.region ? node.region_flag + node.region : node.entry_region + "→" + node.region) + " " + node.seq + (node.sponsor != "" ? " [" + node.sponsor + "]" : "")`,
	"filename_clash":               "Paily Connect.yaml",
	"filename_singbox":             "Paily Connect.json",
	"filename_base64":              "Paily Connect.txt",
	"dist_profile_update_interval": "24",
	// ── Pool hygiene ────────────────────────────────────────────────────
	// Ingress gate (internal/node.gateIncoming): free sources republish the
	// same dead endpoints every round, so new entries are capped per
	// server:port and per zero-yield protocol family.
	"ingress_max_per_endpoint": "3",
	"ingress_zero_yield_quota": "20",
	// Retention for nodes that have never once passed a check. 0 disables.
	// 1 day, not 3: the pool is fed ~1400 mostly-dead nodes a day, and the
	// never-alive rule is the only thing draining them. The live database has
	// run 1 since 2026-11-21 while this default still said 3.
	"node_never_alive_retention_days": "1",
	// Retention for nodes that DID pass a check but whose last success is
	// older than this window (2026-11-15: was-alive-then-dead backlog).
	// 0 disables.
	"node_dead_retention_days":     "3",
	"node_exhausted_archive_hours": "48",
	"node_exhausted_min_checks":    "20",
	// Representative probing (internal/checker GetNodes): alive nodes that
	// share a server are probed via rotating representatives.
	"check_rep_per_server": "2",
	"check_rep_min_group":  "3",
	// Ingress: brand-new nodes a priority-0 source may introduce per round.
	// Higher-priority sources are exempt. 0 disables.
	"ingress_max_new_per_source": "40",
	// Backlog throttle: a source that admits nodes faster than the checker can
	// probe them is throttled by how much it already owes. Unprobed backlog below
	// soft is unthrottled, so a source that keeps up never pays and a brand-new
	// source (backlog 0) can never be throttled by accident.
	"ingress_backlog_soft":     "50",
	"ingress_backlog_hard":     "200",
	"ingress_backlog_soft_cap": "30",
	"ingress_backlog_hard_cap": "10",
	// Dead-node probation: how long a node keeps the "probe every round" right.
	// Beyond this age it competes for its rotation tier like any other dead
	// node. Measured 2026-11-22: an unbounded probation window kept 220 dead
	// nodes on every round and consumed most of the initial phase.
	"check_dead_probation_hours": "24",
	// Retire a dead node that never succeeded once it has been probed this many
	// times, regardless of age. The count replaces the age clock so retirement
	// only happens to nodes that were actually given chances.
	"node_never_alive_min_checks": "5",
	// Port redundancy for self-built Workers (internal/distribution): the same
	// entry is also rendered on these extra TLS ports, comma separated. Empty
	// disables. 8443 measured reachable on both custom-domain and workers.dev
	// entries; 2053 is not, so it is not a default.
	"dist_cf_port_variants": "8443",
	// Enable ECH for eligible nodes, matching the distribution default.
	"ech_enabled": "1",
	// ── Distribution rules (editable in the UI) ─────────────────────────
	"cf_per_worker_max":     "4",
	"dist_region_other_max": "16",
	"dist_per_path_max":     "2",
	// A node the checker probed and found unable to complete a request is
	// dropped from distribution regardless of score. Unverified nodes stay:
	// absence of a verdict is not evidence of failure.
	"dist_require_path_ok":    "1",
	"dist_other_min_score":    "0.70",
	"dist_other_fallback_min": "0.35",
	// Collapse the same host+region published on two ports (443 plus a spare
	// 8443) into one exit. 0 restores dist_per_path_max as the only bound.
	"dist_dedupe_same_server":    "1",
	"dist_allow_paid_selfsigned": "1",
	"dist_selfbuilt_min_score":   "0.35",
	"dist_allow_plaintext":       "0",
	// 1 = only ship endpoints that publish an A record (v4-only audiences).
	"dist_require_ipv4":        "0",
	"dist_selfsigned_fallback": "short",
	"dist_smart_regions":       "",
	"dist_smart_snis":          "",
	// Speed multiplier band. Unmeasured nodes score at the pool median
	// (score_speed_neutral_kbps) so they stay comparable with measured ones.
	"score_speed_neutral_kbps":  "1500",
	"score_speed_mult_min":      "0.45",
	"score_speed_mult_max":      "1.15",
	"score_speed_unusable_kbps": "400", // below this the speed multiplier is zero
	// Below the gate the band is scaled down so a slow node cannot ride low
	// latency into the top grade. 0 disables it, which is also the rollback.
	// Measured 2026-12-06 on 872 alive nodes: S held 169 nodes with throughput
	// p50 10.2 Mbps and minimum 0.5; with the gate S is 101, p50 51.1, min 8.5.
	// 8000 kbps keeps a 1 MB/s node above the 0.70 distribution floor.
	"score_speed_gate_kbps":    "8000",
	"score_speed_gate_penalty": "0.75",
	// Ceiling for nodes with no throughput reading at all. Without it a node that
	// was never speed-tested ranks on latency and jitter alone and can reach grade
	// S: measured 2026-12-07, 11 alive nodes were S with zero speed records and two
	// of them shipped with no speed label. 0.84 sits just under the default S edge.
	"score_unmeasured_max": "0.84",
	// Name stamped on the WARP outbound in generated subscriptions;
	// distribution reads it with this same fallback (F1-20 sweep: the
	// key was read by code but declared nowhere, so the allowlist
	// rejected operator edits to it).
	"warp_name": "WARP",
}
