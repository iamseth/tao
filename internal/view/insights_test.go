package view

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/iamseth/tao/internal/insights"
)

func TestBlockedLabelsAcrossInsightsViews(t *testing.T) {
	report := insights.Report{
		PlansScanned: 1,
		BlockedReasons: []insights.ReasonBucket{
			// Exemplars arrive through the sanitized collection projection.
			{Reason: "lint_test_files", Count: 2, Exemplars: []string{"failure example"}, QualifiedExemplars: []insights.EvidenceExemplar{{RepositoryID: "repo-a", RepositoryName: "Alpha", Value: "failure example"}}},
			{Reason: "other", Count: 1, Exemplars: []string{"unmatched"}},
		},
		Scorecard: insights.Scorecard{Cohorts: []insights.TreatmentCohort{{Key: "pi", Outcomes: insights.CohortOutcomes{Reliability: insights.ReliabilityOutcomes{Infrastructure: []insights.LabelCount{{Label: "blocked_lint_test_files", Count: 2}, {Label: "blocked_other", Count: 1}}}}}}},
	}
	for _, scope := range []InsightsScope{InsightsScopeRepository, InsightsScopeAllRepositories} {
		for _, format := range []InsightsFormat{InsightsFormatReport, InsightsFormatDigest, InsightsFormatScorecard} {
			options := InsightsOptions{Scope: scope, Format: format}
			var first, second bytes.Buffer
			if err := RenderInsights(&first, report, options); err != nil {
				t.Fatal(err)
			}
			if err := RenderInsights(&second, report, options); err != nil {
				t.Fatal(err)
			}
			if first.String() != second.String() || strings.Contains(first.String(), "\x1b") {
				t.Fatalf("unsafe/nondeterministic output: %q", first.String())
			}
			if (format == InsightsFormatReport || (format == InsightsFormatDigest && scope == InsightsScopeRepository)) && !strings.Contains(first.String(), "failure example") {
				t.Fatalf("missing safe exemplar: %s", first.String())
			}
			prefix := ""
			if format == InsightsFormatScorecard {
				prefix = "blocked_"
			}
			for _, label := range []string{"lint_test_files", "other"} {
				if !strings.Contains(first.String(), prefix+label) {
					t.Fatalf("missing %s: %s", prefix+label, first.String())
				}
			}
		}
	}
}

func TestRenderInsightsValidatesOptions(t *testing.T) {
	report := insights.Report{}
	valid := []InsightsOptions{
		{Scope: InsightsScopeRepository, Format: InsightsFormatTrend},
		{Scope: InsightsScopeAllRepositories, Format: InsightsFormatTrend},
		{Scope: InsightsScopeRepository, Format: InsightsFormatScorecard},
		{Scope: InsightsScopeAllRepositories, Format: InsightsFormatScorecard},
		{Scope: InsightsScopeRepository, Format: InsightsFormatReport},
		{Scope: InsightsScopeRepository, Format: InsightsFormatDigest},
		{Scope: InsightsScopeAllRepositories, Format: InsightsFormatReport},
		{Scope: InsightsScopeAllRepositories, Format: InsightsFormatDigest},
	}
	for _, options := range valid {
		var out bytes.Buffer
		if err := RenderInsights(&out, report, options); err != nil {
			t.Errorf("RenderInsights(%+v) error = %v", options, err)
		}
	}

	if err := RenderInsights(nil, report, valid[0]); err == nil || !strings.Contains(err.Error(), "writer is required") {
		t.Fatalf("nil writer error = %v", err)
	}

	for _, test := range []struct {
		name    string
		out     *bytes.Buffer
		options InsightsOptions
		want    string
	}{
		{name: "invalid scope", out: &bytes.Buffer{}, options: InsightsOptions{Scope: "organization", Format: InsightsFormatReport}, want: "invalid insights scope"},
		{name: "invalid format", out: &bytes.Buffer{}, options: InsightsOptions{Scope: InsightsScopeRepository, Format: "json"}, want: "invalid insights format"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := RenderInsights(test.out, report, test.options)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestRenderInsightsScorecard(t *testing.T) {
	options := InsightsOptions{Scope: InsightsScopeRepository, Format: InsightsFormatScorecard}
	var out bytes.Buffer
	if err := RenderInsights(&out, insights.Report{}, options); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Tao Planner Scorecard", "No plan history.", "## Coverage", "plans: 0", "matured: 0; censored: 0", "reasoning effort: 0 sessions recorded", "## Inversions\nnone detected"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	label := strings.Repeat("界", 200)
	report := insights.Report{Scorecard: insights.Scorecard{Coverage: insights.ScorecardCoverage{ReasoningEffortRecorded: 3}, Cohorts: []insights.TreatmentCohort{{Key: label}}}}
	out.Reset()
	if err := RenderInsights(&out, report, options); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "reasoning effort: 3 sessions recorded") {
		t.Fatalf("missing effort count: %s", out.String())
	}
	if !utf8.Valid(out.Bytes()) || strings.Contains(out.String(), label) || !strings.Contains(out.String(), "### Cohort: "+limitDigestText(label)+"\n") {
		t.Fatalf("cohort label was not bounded on a rune boundary:\n%s", out.String())
	}
	if err := RenderInsights(failingWriter{}, report, options); err == nil {
		t.Fatal("writer error was lost")
	}
}

func TestScorecardInterventionPresentation(t *testing.T) {
	for _, tc := range []struct {
		name                                               string
		plans, matured, unknown, maturedUnknown, successes int
		coverage, rate                                     string
	}{
		{"complete", 5, 5, 0, 0, 5, "0/5 (0.0%)", "1.000 [0.566, 1.000] n=5"},
		{"operator", 5, 5, 0, 0, 0, "0/5 (0.0%)", "0.000 [0.000, 0.434] n=5"},
		{"unknown", 5, 5, 5, 5, 0, "5/5 (100.0%)", "0.000 [0.000, 0.434] n=5"},
		{"empty", 0, 0, 0, 0, 0, "0/0 (not applicable)", "0.000 [0.000, 0.000] n=0 sparse"},
		{"sparse", 2, 1, 1, 0, 1, "1/2 (50.0%)", "1.000 [0.207, 1.000] n=1 sparse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := insights.CohortOutcomes{Plans: tc.plans, Matured: tc.matured, UnknownAttributionPlans: tc.unknown, MaturedUnknownAttributionPlans: tc.maturedUnknown, OperatorDirectPlans: 1, OperatorRelayedPlans: 2, OperatorMixedPlans: 3, Quality: insights.QualityOutcomes{Unattended: insights.EstimateRate(tc.successes, tc.matured, 5)}}
			cohort := insights.TreatmentCohort{Key: "pi", Outcomes: o}
			report := insights.Report{Scorecard: insights.Scorecard{
				Coverage: insights.ScorecardCoverage{Plans: tc.plans, Matured: tc.matured, UnknownAttributionPlans: tc.unknown, MaturedUnknownAttributionPlans: tc.maturedUnknown, OperatorDirectPlans: 4, OperatorRelayedPlans: 5, OperatorMixedPlans: 6},
				Cohorts:  []insights.TreatmentCohort{cohort},
				Strata:   []insights.StratumBreakdown{{Stratum: "repository", Key: "repo", Cohorts: []insights.TreatmentCohort{cohort}}},
			}}
			for _, scope := range []InsightsScope{InsightsScopeRepository, InsightsScopeAllRepositories} {
				var out bytes.Buffer
				if err := RenderInsights(&out, report, InsightsOptions{Scope: scope, Format: InsightsFormatScorecard}); err != nil {
					t.Fatal(err)
				}
				count := 2
				if tc.matured > 0 {
					count++
				}
				if got := strings.Count(out.String(), "- unknown attribution (all plans): "+tc.coverage); got != count {
					t.Errorf("coverage rows=%d, want %d:\n%s", got, count, out.String())
				}
				for _, want := range []string{"unattended (observed): " + tc.rate, "- unknown attribution (matured plans):", "not proof of no human involvement", "Unknown coverage stays in the denominator"} {
					if !strings.Contains(out.String(), want) {
						t.Errorf("missing %q:\n%s", want, out.String())
					}
				}
				if got := strings.Count(out.String(), "- observed operator provenance: direct=4; relayed=5; mixed=6\n"); got != 1 {
					t.Errorf("coverage provenance rows=%d, want 1:\n%s", got, out.String())
				}
				if got := strings.Count(out.String(), "- observed operator provenance: direct=1; relayed=2; mixed=3\n"); got != count-1 {
					t.Errorf("cohort provenance rows=%d, want %d:\n%s", got, count-1, out.String())
				}
				if !strings.Contains(out.String(), "Relayed counts plans whose observed operator actions all carried a via label") {
					t.Errorf("missing provenance explanation:\n%s", out.String())
				}
			}
		})
	}
}

func TestScorecardEfficiencyMissingVersusZero(t *testing.T) {
	for _, values := range [][]float64{nil, {0}} {
		estimate := insights.EstimateMedian(values, 5)
		efficiency := insights.EfficiencyMedians{
			Plans: 5, Sessions: estimate, OutputTokens: estimate, TotalTokens: estimate,
			Cost: estimate, ToolCalls: estimate, CostPerOriginalSlice: estimate,
			OutputTokensPerOriginalSlice: estimate, PlanningCost: estimate, PlanningOutputTokens: estimate,
		}
		var out strings.Builder
		renderScorecardEfficiency(&out, efficiency)
		for _, metric := range []string{"sessions", "output tokens", "total tokens", "cost ($)", "tool calls", "cost per original slice ($)", "output tokens per original slice", "planning cost ($)", "planning output tokens"} {
			want := metric + ": not recorded n=0 sparse"
			if len(values) > 0 {
				want = metric + ": 0.00 n=1 sparse"
			}
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in:\n%s", want, out.String())
			}
		}
	}
}

func TestScorecardBoundsLabelsWithoutDigestCap(t *testing.T) {
	label := strings.Repeat("界", 200)
	cohort := insights.TreatmentCohort{
		Key: label, Runtime: label, Provider: label, Model: label, Confidence: insights.TreatmentConfidence(label),
		Outcomes: insights.CohortOutcomes{
			Matured:    5,
			Quality:    insights.QualityOutcomes{FindingSeverities: []insights.LabelCount{{Label: label, Count: 1}}},
			Efficiency: insights.EfficiencyOutcomes{ByRole: []insights.RoleTotals{{Role: label}}},
			Reliability: insights.ReliabilityOutcomes{
				Infrastructure: []insights.LabelCount{{Label: label, Count: 1}},
				Quality:        []insights.LabelCount{{Label: label, Count: 2}},
			},
		},
	}
	sparse := cohort
	sparse.Outcomes.Matured = 4
	report := insights.Report{
		RepositoryCoverage: insights.RepositoryCoverage{Repositories: []insights.RepositoryScanResult{{RepositoryName: label, Status: label}}},
		Scorecard: insights.Scorecard{
			Coverage: insights.ScorecardCoverage{MinimumSamples: 5},
			Cohorts:  []insights.TreatmentCohort{cohort},
			Strata: []insights.StratumBreakdown{
				{Stratum: label, Key: label, Cohorts: []insights.TreatmentCohort{cohort, sparse}},
				{Stratum: "omitted", Key: "sparse-only", Cohorts: []insights.TreatmentCohort{sparse}},
			},
			Inversions:     []insights.Inversion{{Metric: label, CohortA: label, CohortB: label, Stratum: label, Key: label}},
			ExcludedLabels: []insights.ExcludedLabel{{Label: label, Reason: label, Plans: 1}},
		},
	}
	options := InsightsOptions{Scope: InsightsScopeAllRepositories, Format: InsightsFormatScorecard}
	var first, second bytes.Buffer
	for _, out := range []*bytes.Buffer{&first, &second} {
		if err := RenderInsights(out, report, options); err != nil {
			t.Fatal(err)
		}
	}
	text := first.String()
	if text != second.String() || !utf8.Valid(first.Bytes()) || strings.Contains(text, label) {
		t.Fatal("scorecard must be deterministic, UTF-8 safe, and bound every label")
	}
	if first.Len() <= digestMaxBytes || strings.Contains(text, "digest truncated") || !strings.HasSuffix(text, "reason: "+limitDigestText(label)+"\n") {
		t.Fatal("scorecard must render completely beyond the digest cap")
	}
	if strings.Contains(text, "sparse-only") || !strings.Contains(text, "Omitted stratum keys (no non-sparse cohort): 1") {
		t.Fatal("scorecard must omit keys with only sparse cohorts")
	}
	for _, unwanted := range []string{"Failure patterns", "Structured event counters", "Global session telemetry", "Recent agent logs"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("scorecard contains report section %q", unwanted)
		}
	}
}

func TestInsightsProjectionOrdersSharedSections(t *testing.T) {
	repositorySections := []insightsSection{
		insightsSectionPatterns,
		insightsSectionRework,
		insightsSectionSignals,
		insightsSectionTelemetry,
		insightsSectionPlannerRouting,
		insightsSectionOutliers,
	}
	allReportSections := append([]insightsSection{insightsSectionCoverage}, repositorySections...)
	allReportSections = append(allReportSections, insightsSectionRecentLogs)
	allDigestSections := append([]insightsSection(nil), allReportSections...)
	allDigestSections[len(allDigestSections)-2], allDigestSections[len(allDigestSections)-1] = allDigestSections[len(allDigestSections)-1], allDigestSections[len(allDigestSections)-2]

	for _, test := range []struct {
		name    string
		options InsightsOptions
		want    []insightsSection
	}{
		{name: "repository report", options: InsightsOptions{Scope: InsightsScopeRepository, Format: InsightsFormatReport}, want: repositorySections},
		{name: "repository digest", options: InsightsOptions{Scope: InsightsScopeRepository, Format: InsightsFormatDigest}, want: repositorySections},
		{name: "all-repository report", options: InsightsOptions{Scope: InsightsScopeAllRepositories, Format: InsightsFormatReport}, want: allReportSections},
		{name: "all-repository digest", options: InsightsOptions{Scope: InsightsScopeAllRepositories, Format: InsightsFormatDigest}, want: allDigestSections},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := projectInsights(insights.Report{}, test.options).sections
			if !slices.Equal(got, test.want) {
				t.Fatalf("sections = %v, want %v", got, test.want)
			}
		})
	}
}

func TestRenderPlannerRouting(t *testing.T) {
	rate := 2.0 / 3.0
	for _, scope := range []InsightsScope{InsightsScopeRepository, InsightsScopeAllRepositories} {
		for _, format := range []InsightsFormat{InsightsFormatReport, InsightsFormatDigest} {
			report := insights.Report{PlannerRouting: insights.PlannerRoutingReport{
				Records: 4, Randomized: 4, LinkedPlans: 3, Matured: 2, Censored: 1, AttemptsWithoutPlan: 1,
				AttemptCounts: []insights.RoutingAttemptCount{
					{Stage: "slice_empty_session", Outcome: "failed", Count: 2},
					{Stage: "slice_wrote_elsewhere", Outcome: "failed", Count: 1},
					{Stage: "secret\nraw", Outcome: "unsafe\x1b", Count: 3},
				},
				Policies: []insights.RoutingPolicyCohort{{PolicyVersion: "v1", Mode: "randomized", Arms: []insights.RoutingArmCohort{
					{ArmKey: "pi", Assigned: 4, Linked: 3, Matured: 2, Completed: 1, Abandoned: 1, WeightSum: 8, WeightedCompletionRate: &rate},
					{ArmKey: "claude", Assigned: 1, Overrides: 1},
				}}},
			}}
			var out bytes.Buffer
			options := InsightsOptions{Scope: scope, Format: format}
			if err := RenderInsights(&out, report, options); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"Planner routing", "4 records", "v1/randomized", "pi: assigned=4 overrides=0 linked=3 matured=2 censored=1", "weight sum=8.00", "weighted completion=66.7%", "weighted completion=n/a", "Retained diagnostic attempts", "slice_empty_session/failed: 2", "slice_wrote_elsewhere/failed: 1", "unknown/unknown: 3"} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("%+v missing %q:\n%s", options, want, &out)
				}
			}
			if strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "unsafe") {
				t.Fatal("raw attempt label rendered")
			}
			if strings.Index(out.String(), "Planner routing") < strings.Index(out.String(), "Session telemetry") {
				t.Fatal("routing precedes telemetry")
			}
			out.Reset()
			if err := RenderInsights(&out, insights.Report{PlansScanned: 1}, options); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "Retained diagnostic attempts") {
				t.Fatal("empty routing gained attempt output")
			}
			if !strings.Contains(out.String(), "- No planner routing records.") {
				t.Fatalf("empty routing output = %s", &out)
			}
		}
	}
}

func TestSelectDigestOutliers(t *testing.T) {
	out := func(repository, plan string, tokens int64) insights.PlanOutlier {
		return insights.PlanOutlier{RepositoryID: repository, PlanID: plan, OutputTokens: tokens, OutputTokensOutlier: true}
	}
	cost := func(repository, plan string, value float64) insights.PlanOutlier {
		return insights.PlanOutlier{RepositoryID: repository, PlanID: plan, Cost: value, CostOutlier: true}
	}
	both := func(repository, plan string, tokens int64, value float64) insights.PlanOutlier {
		return insights.PlanOutlier{RepositoryID: repository, PlanID: plan, OutputTokens: tokens, Cost: value, OutputTokensOutlier: true, CostOutlier: true}
	}

	for _, test := range []struct {
		name  string
		items []insights.PlanOutlier
		limit int
		want  []string
	}{
		{
			name: "shuffled disjoint rankings",
			items: []insights.PlanOutlier{
				cost("repo", "c2", 20), out("repo", "o2", 200), cost("repo", "c1", 30),
				out("repo", "o1", 300), cost("repo", "c3", 10), out("repo", "o3", 100),
			},
			limit: 5,
			want:  []string{"o1", "c1", "o2", "c2", "o3"},
		},
		{
			name: "overlapping metric leaders",
			items: []insights.PlanOutlier{
				out("repo", "output-2", 90), cost("repo", "cost-2", 80),
				both("repo", "leader", 100, 100), cost("repo", "cost-1", 90), out("repo", "output-3", 80),
			},
			limit: 5,
			want:  []string{"leader", "cost-1", "output-2", "cost-2", "output-3"},
		},
		{
			name: "identity tie breakers",
			items: []insights.PlanOutlier{
				cost("repo-b", "cost", 10), out("repo-a", "zulu", 10), cost("repo-a", "cost", 10),
				out("repo-b", "alpha", 10), out("repo-a", "alpha", 10),
			},
			limit: 5,
			want:  []string{"alpha", "cost", "zulu", "cost", "alpha"},
		},
		{
			name: "fills from unexhausted ranking",
			items: []insights.PlanOutlier{
				cost("repo", "c3", 30), cost("repo", "c1", 50), out("repo", "only-output", 100),
				cost("repo", "c4", 20), cost("repo", "c2", 40), cost("repo", "c5", 10),
			},
			limit: 5,
			want:  []string{"only-output", "c1", "c2", "c3", "c4"},
		},
		{
			name:  "fewer than cap",
			items: []insights.PlanOutlier{cost("repo", "cost", 5), out("repo", "output", 10)},
			limit: 5,
			want:  []string{"output", "cost"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := slices.Clone(test.items)
			got, total := selectDigestOutliers(test.items, test.limit)
			gotPlans := make([]string, 0, len(got))
			for _, item := range got {
				gotPlans = append(gotPlans, item.PlanID)
			}
			if !slices.Equal(gotPlans, test.want) {
				t.Fatalf("selected plans = %v, want %v", gotPlans, test.want)
			}
			if total != len(test.items) {
				t.Fatalf("total = %d, want %d", total, len(test.items))
			}
			if !slices.Equal(test.items, original) {
				t.Fatalf("selector mutated input: got %+v, want %+v", test.items, original)
			}
		})
	}
}

func TestRenderOutliersDigestDisclosureAndUncappedReport(t *testing.T) {
	items := make([]insights.PlanOutlier, 0, digestMaxOutlierPlans+2)
	for i, planID := range []string{"g", "f", "e", "d", "c", "b", "a"} {
		items = append(items, insights.PlanOutlier{PlanID: planID, OutputTokens: int64(i), OutputTokensOutlier: true})
	}

	for _, test := range []struct {
		name       string
		items      []insights.PlanOutlier
		want       string
		wantAbsent string
	}{
		{name: "one omitted", items: items[:6], want: "Showing 5 of 6 outlier plans; 1 outlier plan omitted."},
		{name: "multiple omitted", items: items, want: "Showing 5 of 7 outlier plans; 2 outlier plans omitted."},
		{name: "none omitted", items: items[:5], wantAbsent: "omitted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var rendered bytes.Buffer
			projection := insightsProjection{report: insights.Report{OutlierPlans: test.items}, options: InsightsOptions{Format: InsightsFormatDigest}}
			if err := projection.renderOutliers(&rendered); err != nil {
				t.Fatal(err)
			}
			if test.want != "" && !strings.Contains(rendered.String(), test.want) {
				t.Fatalf("digest missing %q:\n%s", test.want, rendered.String())
			}
			if test.wantAbsent != "" && strings.Contains(rendered.String(), test.wantAbsent) {
				t.Fatalf("digest unexpectedly contains %q:\n%s", test.wantAbsent, rendered.String())
			}
		})
	}

	var report bytes.Buffer
	projection := insightsProjection{report: insights.Report{OutlierPlans: items}, options: InsightsOptions{Format: InsightsFormatReport}}
	if err := projection.renderOutliers(&report); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if !strings.Contains(report.String(), "  "+item.PlanID+":") {
			t.Errorf("uncapped report missing plan %q:\n%s", item.PlanID, report.String())
		}
	}
}

func TestRenderSignalContextByScopeAndFormat(t *testing.T) {
	latest := time.Date(2026, 8, 18, 14, 30, 5, 0, time.FixedZone("fixture", -7*60*60))
	report := insights.Report{
		Signals: insights.SignalCounts{SessionTimeout: 3, SliceResumeFailed: 1, VerificationCommandInvalid: 2},
		SignalEvidence: insights.SignalEvidence{
			SessionTimeout:             insights.SignalObservation{Count: 3, Plans: 2, Repositories: 2, MissingTimestamps: 1, LatestTimestamp: &latest},
			SliceResumeAttempted:       insights.SignalObservation{Count: 4, Plans: 1, Repositories: 1, LatestTimestamp: &latest},
			SliceResumeFailed:          insights.SignalObservation{Count: 1, Plans: 1, Repositories: 1},
			VerificationCommandInvalid: insights.SignalObservation{Count: 2, Plans: 2, Repositories: 1},
		},
	}

	for _, test := range []struct {
		name       string
		options    InsightsOptions
		want       []string
		wantAbsent string
	}{
		{
			name:    "repository report uses timestamps and omits repository breadth",
			options: InsightsOptions{Scope: InsightsScopeRepository, Format: InsightsFormatReport},
			want: []string{
				"session_timeout: 3 — observed across 2 plans; latest timestamped occurrence 2026-08-18T21:30:05Z; timestamps unavailable for 1 of 3 events",
				"slice_resume_attempted: 4 — observed across 1 plan; latest 2026-08-18T21:30:05Z\n  slice_resume_failed: 1",
				"verification_command_invalid: 2 — observed across 2 plans; latest occurrence unavailable (historical events lack timestamps)",
				"plan_commit_guard: 0",
			},
			wantAbsent: "repositories",
		},
		{
			name:    "all-repository digest uses dates and repository breadth",
			options: InsightsOptions{Scope: InsightsScopeAllRepositories, Format: InsightsFormatDigest},
			want: []string{
				"session_timeout: 3 — observed across 2 plans / 2 repositories; latest timestamped occurrence 2026-08-18; timestamps unavailable for 1 of 3 events",
				"slice_resume_attempted: 4 — observed across 1 plan / 1 repository; latest 2026-08-18\n- slice_resume_failed: 1",
				"slice_resume_failed: 1 — observed across 1 plan / 1 repository; latest occurrence unavailable (historical events lack timestamps)",
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out bytes.Buffer
			projection := insightsProjection{report: report, options: test.options}
			if err := projection.renderSignals(&out); err != nil {
				t.Fatal(err)
			}
			for _, want := range test.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("signals missing %q:\n%s", want, out.String())
				}
			}
			if test.wantAbsent != "" && strings.Contains(out.String(), test.wantAbsent) {
				t.Errorf("signals unexpectedly contain %q:\n%s", test.wantAbsent, out.String())
			}
		})
	}
}

func TestRenderRecentLogCoverageLimits(t *testing.T) {
	coverage := func(eligible, scanned int) insights.LogCoverage {
		return insights.LogCoverage{Eligible: eligible, Scanned: scanned}
	}
	tests := []struct {
		name        string
		report      insights.RecentLogReport
		want        []string
		wantAbsent  []string
		orderedRows []string
	}{
		{
			name: "complete coverage stays concise",
			report: insights.RecentLogReport{
				Coverage: coverage(2, 2),
				Repositories: []insights.RepositoryLogCoverage{
					{RepositoryID: "repo-b", RepositoryName: "beta", Coverage: coverage(1, 1)},
					{RepositoryID: "repo-a", RepositoryName: "alpha", Coverage: coverage(1, 1)},
				},
			},
			wantAbsent: []string{"Repository coverage limits:", "alpha [repo-a]", "beta [repo-b]"},
		},
		{
			name: "partially unavailable coverage is qualified and ordered",
			report: insights.RecentLogReport{
				Coverage: insights.LogCoverage{Eligible: 3, Scanned: 1, MissingRecency: 1, Missing: 1, Unreadable: 1},
				Repositories: []insights.RepositoryLogCoverage{
					{RepositoryID: "repo-z", RepositoryName: "zeta", Coverage: insights.LogCoverage{Eligible: 1, Missing: 1}},
					{RepositoryID: "repo-a", RepositoryName: "alpha", Coverage: coverage(1, 1)},
					{RepositoryID: "repo-m", RepositoryName: "middle", Coverage: insights.LogCoverage{Eligible: 1, MissingRecency: 1, Unreadable: 1}},
				},
			},
			want: []string{
				"Repository coverage limits:",
				"middle [repo-m]: eligible=1 scanned=0 missing_recency=1 outside_window=0 missing=0 unreadable=1 unsupported=0 oversized=0 work_limited=0",
				"zeta [repo-z]: eligible=1 scanned=0 missing_recency=0 outside_window=0 missing=1 unreadable=0 unsupported=0 oversized=0 work_limited=0",
			},
			wantAbsent:  []string{"alpha [repo-a]"},
			orderedRows: []string{"middle [repo-m]", "zeta [repo-z]"},
		},
		{
			name: "oversized coverage is disclosed",
			report: insights.RecentLogReport{
				Coverage:     insights.LogCoverage{Eligible: 1, Oversized: 1},
				Repositories: []insights.RepositoryLogCoverage{{RepositoryID: "repo-a", RepositoryName: "alpha", Coverage: insights.LogCoverage{Eligible: 1, Oversized: 1}}},
			},
			want: []string{"alpha [repo-a]: eligible=1 scanned=0 missing_recency=0 outside_window=0 missing=0 unreadable=0 unsupported=0 oversized=1 work_limited=0"},
		},
		{
			name: "work-limited coverage is disclosed",
			report: insights.RecentLogReport{
				Coverage:     insights.LogCoverage{Eligible: 1, WorkLimited: 1},
				Repositories: []insights.RepositoryLogCoverage{{RepositoryID: "repo-a", RepositoryName: "alpha", Coverage: insights.LogCoverage{Eligible: 1, WorkLimited: 1}}},
			},
			want: []string{"alpha [repo-a]: eligible=1 scanned=0 missing_recency=0 outside_window=0 missing=0 unreadable=0 unsupported=0 oversized=0 work_limited=1"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := renderRecentLogSignals(&out, test.report, allReportMaxSignals, false); err != nil {
				t.Fatal(err)
			}
			text := out.String()
			for _, want := range test.want {
				if !strings.Contains(text, want) {
					t.Errorf("output missing %q:\n%s", want, text)
				}
			}
			for _, absent := range test.wantAbsent {
				if strings.Contains(text, absent) {
					t.Errorf("output unexpectedly contains %q:\n%s", absent, text)
				}
			}
			last := -1
			for _, row := range test.orderedRows {
				index := strings.Index(text, row)
				if index <= last {
					t.Fatalf("coverage rows not ordered as %v:\n%s", test.orderedRows, text)
				}
				last = index
			}
		})
	}
}

func TestRepositoryInsightsDoNotRenderRecentLogCoverage(t *testing.T) {
	report := insights.Report{PlansScanned: 1, RecentLogs: insights.RecentLogReport{
		Coverage:     insights.LogCoverage{Eligible: 1, WorkLimited: 1},
		Repositories: []insights.RepositoryLogCoverage{{RepositoryID: "repo-a", RepositoryName: "alpha", Coverage: insights.LogCoverage{Eligible: 1, WorkLimited: 1}}},
	}}
	var out bytes.Buffer
	if err := RenderInsights(&out, report, InsightsOptions{Scope: InsightsScopeRepository, Format: InsightsFormatReport}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Coverage:") || strings.Contains(out.String(), "alpha [repo-a]") {
		t.Fatalf("repository output changed to include all-repository log coverage:\n%s", out.String())
	}
}

func TestLimitDigestKeepsCompleteLinesAndNamesCutSection(t *testing.T) {
	header := "# Digest\n"
	first := "\n## Rework loops\n- complete\n"
	last := "\n## Repository-qualified outlier plans\n- 界\n"
	row := "- " + strings.Repeat("界", digestMaxBytes) + "\n"
	start := len(header) + len(first)
	got := limitDigest(header+first+last+row, []int{len(header), start})
	want := header + first + last + "… digest truncated in Repository-qualified outlier plans\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// The last section starts under the cap but its notice would not fit.
	padded := first + strings.Repeat("x", digestMaxBytes-start-2) + "\n"
	got = limitDigest(header+padded+last, []int{len(header), len(header) + len(padded)})
	want = header + first + "… digest truncated in Rework loops\n"
	if got != want {
		t.Fatalf("cut across section boundary: got %q, want %q", got, want)
	}
	exact := strings.Repeat("x", digestMaxBytes-1) + "\n"
	if limitDigest(exact, nil) != exact {
		t.Fatal("digest at the byte limit changed")
	}
}

func TestInsightsDigestTruncationPreservesUTF8AtBoundaries(t *testing.T) {
	for _, test := range []struct {
		name string
		text string
		max  int
		want string
	}{
		{name: "exact ASCII boundary", text: "abcd", max: 4, want: "abcd"},
		{name: "ASCII over boundary", text: "abcde", max: 4, want: "abcd"},
		{name: "exact multibyte boundary", text: "a界", max: 4, want: "a界"},
		{name: "inside multibyte rune", text: "a界b", max: 3, want: "a"},
		{name: "zero boundary", text: "界", max: 0, want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := truncateUTF8(test.text, test.max)
			if got != test.want {
				t.Fatalf("truncateUTF8(%q, %d) = %q, want %q", test.text, test.max, got, test.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result %q is not valid UTF-8", got)
			}
		})
	}
}

func TestInsightsDigestTextCapNormalizesAndPreservesUTF8(t *testing.T) {
	got := limitDigestText("  alpha\n beta  ")
	if got != "alpha beta" {
		t.Fatalf("normalized text = %q", got)
	}

	got = limitDigestText(strings.Repeat("界", digestMaxTextBytes))
	if len(got) > digestMaxTextBytes || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
		t.Fatalf("bounded text length=%d valid=%t suffix=%t", len(got), utf8.ValidString(got), strings.HasSuffix(got, "…"))
	}
}
