package main

import "fmt"

const taskUID = "4-0081"

func buildReport(opts Options, baseline, guarded WorkloadResult, campaign FenceCampaignReport, idempotency IdempotencyReport, recovery RecoveryReport) *Report {
	ratio := 0.0
	if baseline.Throughput > 0 {
		ratio = guarded.Throughput / baseline.Throughput
	}

	duplicateProblems := campaign.DuplicateWALRecords + idempotency.DuplicateWALFrames + idempotency.DifferentLSNAcks
	lostRecords := baseline.Missing + guarded.Missing + campaign.PersistentLostRecords + recovery.LostRecords

	gates := []Gate{
		{
			Name:     "normal_throughput_at_least_85_percent_baseline",
			Required: "guarded_normal_throughput_ratio >= 0.85",
			Actual:   fmt.Sprintf("ratio=%.4f baseline=%.1f tps guarded=%.1f tps", ratio, baseline.Throughput, guarded.Throughput),
			Passed: ratio >= 0.85 &&
				baseline.Failed == 0 && guarded.Failed == 0 &&
				baseline.Missing == 0 && guarded.Missing == 0,
		},
		{
			Name:     "fence_takes_effect_within_2_seconds",
			Required: "max_fence_latency_ms <= 2000",
			Actual:   campaign.MaxFenceLatencyMS,
			Passed:   campaign.MaxFenceLatencyMS > 0 && campaign.MaxFenceLatencyMS <= 2000,
		},
		{
			Name:     "brief_switch_rejection_within_500_ms",
			Required: "max_reject_window_ms <= 500",
			Actual:   campaign.MaxRejectWindowMS,
			Passed:   campaign.MaxRejectWindowMS > 0 && campaign.MaxRejectWindowMS <= 500,
		},
		{
			Name:     "old_generation_visible_writes_zero",
			Required: "old_generation_visible_writes == 0 after every fence boundary",
			Actual:   campaign.OldGenerationVisibleWrites,
			Passed:   campaign.OldGenerationVisibleWrites == 0,
		},
		{
			Name:     "old_generation_duplicate_confirmations_zero",
			Required: "old_duplicate_successes == 0",
			Actual:   fmt.Sprintf("attempts=%d successes=%d", campaign.OldDuplicateAttempts, campaign.OldDuplicateSuccesses),
			Passed:   campaign.OldDuplicateSuccesses == 0,
		},
		{
			Name:     "idempotent_replays_do_not_duplicate_wal",
			Required: "duplicate_wal_frames + different_lsn_acks == 0",
			Actual:   duplicateProblems,
			Passed:   duplicateProblems == 0,
		},
		{
			Name:     "durable_records_not_lost",
			Required: "verified missing/lost records across workloads, campaign, and recovery == 0",
			Actual:   lostRecords,
			Passed:   lostRecords == 0,
		},
		{
			Name:     "torn_tail_recovery_and_clean_reopen",
			Required: "torn_tail_recovered=true and clean_reopen_ok=true and recovery.lost_records=0",
			Actual:   fmt.Sprintf("torn=%v clean_reopen=%v lost=%d", recovery.TornTailRecovered, recovery.CleanReopenOK, recovery.LostRecords),
			Passed:   recovery.TornTailRecovered && recovery.CleanReopenOK && recovery.LostRecords == 0,
		},
		{
			Name:     "all_fence_cycles_recovered_to_final_generation",
			Required: fmt.Sprintf("cycles_passed=%d/%d and final_generation=%d", opts.Cycles, opts.Cycles, opts.Cycles+1),
			Actual:   fmt.Sprintf("cycles_passed=%d final_generation=%d", campaign.CyclesPassed, campaign.FinalGeneration),
			Passed:   campaign.CyclesPassed == opts.Cycles && campaign.FinalGeneration == uint64(opts.Cycles+1),
		},
	}

	failures := make([]string, 0)
	for _, gate := range gates {
		if !gate.Passed {
			failures = append(failures, fmt.Sprintf("%s (required %s, actual %v)", gate.Name, gate.Required, gate.Actual))
		}
	}

	return &Report{
		UID:             taskUID,
		GeneratedAt:     nowRFC3339(),
		GoVersion:       goVersion(),
		Options:         opts,
		Baseline:        baseline,
		GuardedNormal:   guarded,
		ThroughputRatio: ratio,
		FenceCampaign:   campaign,
		Idempotency:     idempotency,
		Recovery:        recovery,
		Gates:           gates,
		Passed:          len(failures) == 0,
		Failures:        failures,
	}
}
