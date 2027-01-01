package split

import (
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeMetricCall struct {
	ifIndex int
	metric  int
	auto    bool
}

type fakePriorityOps struct {
	calls       []fakeMetricCall
	policyWrite []uint32
	policyDel   int

	policyValue  uint32
	policyExists bool

	failSet         map[int]bool
	failPolicyWrite bool
}

func (f *fakePriorityOps) SetMetric(ifIndex int, metric int, auto bool) error {
	f.calls = append(f.calls, fakeMetricCall{ifIndex: ifIndex, metric: metric, auto: auto})
	if f.failSet[ifIndex] {
		return errors.New("access denied")
	}
	return nil
}

func (f *fakePriorityOps) ReadMinimizeConnections() (uint32, bool, error) {
	return f.policyValue, f.policyExists, nil
}

func (f *fakePriorityOps) WriteMinimizeConnections(value uint32) error {
	if f.failPolicyWrite {
		return errors.New("access denied")
	}
	f.policyWrite = append(f.policyWrite, value)
	return nil
}

func (f *fakePriorityOps) DeleteMinimizeConnections() error {
	f.policyDel++
	return nil
}

func (f *fakePriorityOps) Now() time.Time { return time.Unix(1700000000, 0) }

func sampleAdapters() []Adapter {
	return []Adapter{
		{ID: `\\W`, Name: "以太网", Type: AdapterEthernet, Up: true, IfIndex: 1, IPv4: "10.10.1.20", Metric: 25, AutoMetric: true},
		{ID: `\\H`, Name: "WLAN", Type: AdapterWiFi, Up: true, IfIndex: 2, IPv4: "172.20.10.2", Metric: 35, AutoMetric: true},
	}
}

func defaultPriority() PrioritySettings {
	return PrioritySettings{Enabled: true, CampusMetric: 10, HotspotMetric: 60, DisableMinimizeConnections: true}
}

func TestBuildPriorityPlanPlansWiredFirst(t *testing.T) {
	plan, err := BuildPriorityPlan(defaultPriority(), sampleAdapters(), `\\W`, `\\H`)
	if err != nil {
		t.Fatalf("BuildPriorityPlan: %v", err)
	}
	if len(plan.Changes) != 2 {
		t.Fatalf("expected two metric changes, got %+v", plan.Changes)
	}
	wired, hotspot := plan.Changes[0], plan.Changes[1]
	if wired.IfIndex != 1 || wired.From != 25 || wired.To != 10 || !wired.FromAuto {
		t.Errorf("unexpected wired change: %+v", wired)
	}
	if hotspot.IfIndex != 2 || hotspot.From != 35 || hotspot.To != 60 {
		t.Errorf("unexpected hotspot change: %+v", hotspot)
	}
	if !plan.DisableMinimizeConnections {
		t.Errorf("policy should be disabled by the plan")
	}
	if len(plan.Warnings) != 0 {
		t.Errorf("no warnings expected for clean adapters: %v", plan.Warnings)
	}
}

func TestBuildPriorityPlanIsIdempotent(t *testing.T) {
	adapters := sampleAdapters()
	adapters[0].Metric, adapters[0].AutoMetric = 10, false
	adapters[1].Metric, adapters[1].AutoMetric = 60, false
	plan, err := BuildPriorityPlan(defaultPriority(), adapters, `\\W`, `\\H`)
	if err != nil {
		t.Fatalf("BuildPriorityPlan: %v", err)
	}
	if len(plan.Changes) != 0 {
		t.Fatalf("nothing should change when metrics already match: %+v", plan.Changes)
	}
	if !plan.DisableMinimizeConnections {
		t.Errorf("policy change is independent of metric equality")
	}
}

func TestBuildPriorityPlanDisabled(t *testing.T) {
	settings := defaultPriority()
	settings.Enabled = false
	plan, err := BuildPriorityPlan(settings, sampleAdapters(), "", "")
	if err != nil {
		t.Fatalf("disabled priority must not require adapters: %v", err)
	}
	if !plan.Empty() {
		t.Fatalf("disabled priority must be empty: %+v", plan)
	}
}

func TestBuildPriorityPlanValidation(t *testing.T) {
	settings := defaultPriority()
	settings.CampusMetric = 70
	if _, err := BuildPriorityPlan(settings, sampleAdapters(), `\\W`, `\\H`); err == nil {
		t.Errorf("hotspot metric must be greater than wired metric")
	}
	if _, err := BuildPriorityPlan(defaultPriority(), sampleAdapters(), `\\missing`, `\\H`); err == nil {
		t.Errorf("missing wired adapter must fail")
	}
	if _, err := BuildPriorityPlan(defaultPriority(), sampleAdapters(), `\\W`, `\\W`); err == nil {
		t.Errorf("same adapter for both roles must fail")
	}
}

func TestBuildPriorityPlanWarnsAboutVirtualOrOfflineAdapters(t *testing.T) {
	adapters := sampleAdapters()
	adapters[0].Virtual = true
	adapters[1].Up = false
	adapters[1].Type = AdapterOther
	plan, err := BuildPriorityPlan(defaultPriority(), adapters, `\\W`, `\\H`)
	if err != nil {
		t.Fatalf("BuildPriorityPlan: %v", err)
	}
	if len(plan.Warnings) < 3 {
		t.Fatalf("expected warnings about virtual/offline/type, got %v", plan.Warnings)
	}
}

func TestApplyPriorityWritesMetricsAndPolicy(t *testing.T) {
	plan, _ := BuildPriorityPlan(defaultPriority(), sampleAdapters(), `\\W`, `\\H`)
	ops := &fakePriorityOps{}
	backup, err := ApplyPriority(plan, ops)
	if err != nil {
		t.Fatalf("ApplyPriority: %v", err)
	}
	if len(ops.calls) != 2 || ops.calls[0] != (fakeMetricCall{1, 10, false}) || ops.calls[1] != (fakeMetricCall{2, 60, false}) {
		t.Fatalf("unexpected metric calls: %+v", ops.calls)
	}
	if len(ops.policyWrite) != 1 || ops.policyWrite[0] != 0 {
		t.Fatalf("policy should be written to 0, got %v", ops.policyWrite)
	}
	if len(backup.Metrics) != 2 || backup.Metrics[0].Metric != 25 || !backup.Metrics[0].Auto || backup.Metrics[1].Metric != 35 {
		t.Fatalf("backup does not capture previous metrics: %+v", backup.Metrics)
	}
	if backup.Policy == nil || backup.Policy.Exists {
		t.Fatalf("backup should record an absent policy: %+v", backup.Policy)
	}
}

func TestApplyPrioritySkipsPolicyWhenAlreadyDisabled(t *testing.T) {
	plan, _ := BuildPriorityPlan(defaultPriority(), sampleAdapters(), `\\W`, `\\H`)
	ops := &fakePriorityOps{policyValue: 0, policyExists: true}
	backup, err := ApplyPriority(plan, ops)
	if err != nil {
		t.Fatalf("ApplyPriority: %v", err)
	}
	if len(ops.policyWrite) != 0 {
		t.Fatalf("existing disabled policy must not be rewritten: %v", ops.policyWrite)
	}
	if backup.Policy != nil {
		t.Fatalf("no policy rollback needed: %+v", backup.Policy)
	}
}

func TestApplyPriorityRollsBackOnMetricFailure(t *testing.T) {
	plan, _ := BuildPriorityPlan(defaultPriority(), sampleAdapters(), `\\W`, `\\H`)
	ops := &fakePriorityOps{failSet: map[int]bool{2: true}}
	if _, err := ApplyPriority(plan, ops); err == nil {
		t.Fatalf("expected failure")
	}
	if len(ops.calls) != 3 {
		t.Fatalf("expected failed write plus rollback, got %+v", ops.calls)
	}
	rollback := ops.calls[2]
	if rollback != (fakeMetricCall{1, 25, true}) {
		t.Fatalf("wired adapter was not rolled back: %+v", rollback)
	}
	if len(ops.policyWrite) != 0 {
		t.Fatalf("policy must not be touched after a failed metric write")
	}
}

func TestApplyPriorityRollsBackOnPolicyFailure(t *testing.T) {
	plan, _ := BuildPriorityPlan(defaultPriority(), sampleAdapters(), `\\W`, `\\H`)
	ops := &fakePriorityOps{failPolicyWrite: true}
	if _, err := ApplyPriority(plan, ops); err == nil {
		t.Fatalf("expected failure")
	}
	// two writes, two rollbacks (hotspot then wired)
	if len(ops.calls) != 4 {
		t.Fatalf("expected rollbacks after policy failure: %+v", ops.calls)
	}
	if ops.calls[2] != (fakeMetricCall{2, 35, true}) || ops.calls[3] != (fakeMetricCall{1, 25, true}) {
		t.Fatalf("rollback order unexpected: %+v", ops.calls[2:])
	}
}

func TestRestorePriorityRestoresMetricsAndDeletesNewPolicy(t *testing.T) {
	ops := &fakePriorityOps{}
	backup := PriorityBackup{Metrics: []MetricBackup{
		{AdapterName: "以太网", IfIndex: 1, Metric: 25, Auto: true},
		{AdapterName: "WLAN", IfIndex: 2, Metric: 35, Auto: false},
	}, Policy: &PolicyBackup{Exists: false}}
	if err := RestorePriority(backup, ops); err != nil {
		t.Fatalf("RestorePriority: %v", err)
	}
	if len(ops.calls) != 2 || ops.calls[0] != (fakeMetricCall{2, 35, false}) || ops.calls[1] != (fakeMetricCall{1, 25, true}) {
		t.Fatalf("restore calls unexpected: %+v", ops.calls)
	}
	if ops.policyDel != 1 || len(ops.policyWrite) != 0 {
		t.Fatalf("policy should be deleted, writes=%v deletes=%d", ops.policyWrite, ops.policyDel)
	}
}

func TestRestorePriorityRestoresExistingPolicyValue(t *testing.T) {
	ops := &fakePriorityOps{}
	backup := PriorityBackup{Policy: &PolicyBackup{Exists: true, Value: 1}}
	if err := RestorePriority(backup, ops); err != nil {
		t.Fatalf("RestorePriority: %v", err)
	}
	if len(ops.policyWrite) != 1 || ops.policyWrite[0] != 1 || ops.policyDel != 0 {
		t.Fatalf("existing policy value should be written back: writes=%v deletes=%d", ops.policyWrite, ops.policyDel)
	}
}

func TestDescribePlan(t *testing.T) {
	plan, _ := BuildPriorityPlan(defaultPriority(), sampleAdapters(), `\\W`, `\\H`)
	text := DescribePlan(plan)
	for _, want := range []string{"以太网 跃点数 25(自动) → 10", "WLAN 跃点数 35(自动) → 60", "尽量减少同时连接的数目"} {
		if !strings.Contains(text, want) {
			t.Errorf("description missing %q: %s", want, text)
		}
	}
	if DescribePlan(PriorityPlan{}) != "网卡优先级已符合要求，无需调整" {
		t.Errorf("unexpected empty description")
	}
}
