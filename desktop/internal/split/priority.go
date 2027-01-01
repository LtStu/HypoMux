package split

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// MetricChange is a single interface metric edit planned for one adapter.
type MetricChange struct {
	AdapterID   string `json:"adapter_id"`
	AdapterName string `json:"adapter_name"`
	IfIndex     int    `json:"if_index"`
	From        int    `json:"from"`
	FromAuto    bool   `json:"from_auto"`
	To          int    `json:"to"`
}

// PriorityPlan is the diff between the current adapter metrics and the
// desired wired-first / hotspot-second layout.
type PriorityPlan struct {
	Changes []MetricChange `json:"changes"`
	// DisableMinimizeConnections is true when the plan wants the Windows
	// "minimize the number of simultaneous connections" policy turned off.
	DisableMinimizeConnections bool     `json:"disable_minimize_connections"`
	Warnings                   []string `json:"warnings,omitempty"`
}

// Empty reports whether the plan would not change anything.
func (p PriorityPlan) Empty() bool {
	return len(p.Changes) == 0 && !p.DisableMinimizeConnections
}

// BuildPriorityPlan compares the configured priorities with the live adapters
// and returns the edits required. Nothing is written to the system here.
func emptyPriorityPlan() PriorityPlan { return PriorityPlan{Changes: []MetricChange{}} }

func BuildPriorityPlan(settings PrioritySettings, adapters []Adapter, wiredID, hotspotID string) (PriorityPlan, error) {
	plan := PriorityPlan{Changes: []MetricChange{}, DisableMinimizeConnections: settings.DisableMinimizeConnections}
	if !settings.Enabled {
		plan.DisableMinimizeConnections = false
		return plan, nil
	}
	if settings.HotspotMetric <= settings.CampusMetric {
		return emptyPriorityPlan(), errors.New("热点网卡的跃点数必须大于有线网卡")
	}
	if settings.CampusMetric < 1 || settings.HotspotMetric > 9999 {
		return emptyPriorityPlan(), errors.New("跃点数必须在 1-9999 之间")
	}
	wired, ok := FindAdapter(adapters, wiredID)
	if !ok {
		return emptyPriorityPlan(), errors.New("未找到有线网卡，请先在页面上选择")
	}
	hotspot, ok := FindAdapter(adapters, hotspotID)
	if !ok {
		return emptyPriorityPlan(), errors.New("未找到热点网卡，请先在页面上选择")
	}
	if wired.ID == hotspot.ID {
		return emptyPriorityPlan(), errors.New("有线网卡与热点网卡不能是同一张网卡")
	}
	if wired.Virtual {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("所选有线网卡 %s 看起来是虚拟网卡，请确认它确实是校园网出口", wired.Name))
	}
	if hotspot.Virtual {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("所选热点网卡 %s 看起来是虚拟网卡，请确认它确实是手机热点", hotspot.Name))
	}
	if !wired.Up {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("有线网卡 %s 当前未连接，跃点数仍会预先写入", wired.Name))
	}
	if !hotspot.Up {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("热点网卡 %s 当前未连接，跃点数仍会预先写入", hotspot.Name))
	}
	if hotspot.Type != AdapterWiFi {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("热点网卡 %s 不是 Wi-Fi 网卡；如果使用 USB 网络共享可忽略", hotspot.Name))
	}
	for _, target := range []struct {
		adapter Adapter
		metric  int
	}{{wired, settings.CampusMetric}, {hotspot, settings.HotspotMetric}} {
		if target.adapter.Metric == target.metric && !target.adapter.AutoMetric {
			continue
		}
		plan.Changes = append(plan.Changes, MetricChange{
			AdapterID:   target.adapter.ID,
			AdapterName: target.adapter.Name,
			IfIndex:     target.adapter.IfIndex,
			From:        target.adapter.Metric,
			FromAuto:    target.adapter.AutoMetric,
			To:          target.metric,
		})
	}
	return plan, nil
}

// MinimizeConnectionsValue is the registry value written to the Windows
// "Minimize the number of simultaneous connections" policy to turn it off.
const MinimizeConnectionsValue uint32 = 0

// PriorityBackup stores the pre-change state so it can be restored exactly.
type PriorityBackup struct {
	Metrics   []MetricBackup `json:"metrics"`
	Policy    *PolicyBackup  `json:"policy,omitempty"`
	AppliedAt time.Time      `json:"applied_at"`
}

type MetricBackup struct {
	AdapterID   string `json:"adapter_id"`
	AdapterName string `json:"adapter_name"`
	IfIndex     int    `json:"if_index"`
	Metric      int    `json:"metric"`
	Auto        bool   `json:"auto"`
}

type PolicyBackup struct {
	Value  uint32 `json:"value"`
	Exists bool   `json:"exists"`
}

// PriorityOps abstracts the Windows writes so the orchestration is testable.
type PriorityOps interface {
	SetMetric(ifIndex int, metric int, auto bool) error
	ReadMinimizeConnections() (value uint32, exists bool, err error)
	WriteMinimizeConnections(value uint32) error
	DeleteMinimizeConnections() error
	Now() time.Time
}

// ApplyPriority writes the plan and returns a backup for RestorePriority.
// Partially applied changes are rolled back on the first failure.
func ApplyPriority(plan PriorityPlan, ops PriorityOps) (PriorityBackup, error) {
	backup := PriorityBackup{AppliedAt: ops.Now()}
	applied := make([]MetricBackup, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		if err := ops.SetMetric(change.IfIndex, change.To, false); err != nil {
			rollbackMetrics(applied, ops)
			return PriorityBackup{}, fmt.Errorf("调整网卡 %s 失败：%w", change.AdapterName, err)
		}
		entry := MetricBackup{AdapterID: change.AdapterID, AdapterName: change.AdapterName, IfIndex: change.IfIndex, Metric: change.From, Auto: change.FromAuto}
		applied = append(applied, entry)
	}
	backup.Metrics = applied
	if plan.DisableMinimizeConnections {
		value, exists, err := ops.ReadMinimizeConnections()
		if err != nil {
			rollbackMetrics(applied, ops)
			return PriorityBackup{}, fmt.Errorf("读取系统连接策略失败：%w", err)
		}
		if !exists || value != MinimizeConnectionsValue {
			if err := ops.WriteMinimizeConnections(MinimizeConnectionsValue); err != nil {
				rollbackMetrics(applied, ops)
				return PriorityBackup{}, fmt.Errorf("关闭“尽量减少同时连接数”策略失败：%w", err)
			}
			backup.Policy = &PolicyBackup{Value: value, Exists: exists}
		}
	}
	return backup, nil
}

func rollbackMetrics(applied []MetricBackup, ops PriorityOps) {
	for i := len(applied) - 1; i >= 0; i-- {
		entry := applied[i]
		_ = ops.SetMetric(entry.IfIndex, entry.Metric, entry.Auto)
	}
}

// RestorePriority undoes a previous ApplyPriority. It keeps going after an
// individual error and reports everything that failed.
func RestorePriority(backup PriorityBackup, ops PriorityOps) error {
	var errs []error
	for i := len(backup.Metrics) - 1; i >= 0; i-- {
		entry := backup.Metrics[i]
		if err := ops.SetMetric(entry.IfIndex, entry.Metric, entry.Auto); err != nil {
			errs = append(errs, fmt.Errorf("恢复网卡 %s 跃点数失败：%w", entry.AdapterName, err))
		}
	}
	if backup.Policy != nil {
		if backup.Policy.Exists {
			if err := ops.WriteMinimizeConnections(backup.Policy.Value); err != nil {
				errs = append(errs, fmt.Errorf("恢复连接策略失败：%w", err))
			}
		} else if err := ops.DeleteMinimizeConnections(); err != nil {
			errs = append(errs, fmt.Errorf("恢复连接策略失败：%w", err))
		}
	}
	return errors.Join(errs...)
}

// DescribePlan renders a compact, human-readable summary for logs and CLI.
func DescribePlan(plan PriorityPlan) string {
	if plan.Empty() {
		return "网卡优先级已符合要求，无需调整"
	}
	parts := make([]string, 0, len(plan.Changes)+1)
	for _, change := range plan.Changes {
		from := fmt.Sprintf("%d", change.From)
		if change.FromAuto {
			from += "(自动)"
		}
		parts = append(parts, fmt.Sprintf("%s 跃点数 %s → %d", change.AdapterName, from, change.To))
	}
	if plan.DisableMinimizeConnections {
		parts = append(parts, "关闭“尽量减少同时连接的数目”策略")
	}
	return strings.Join(parts, "；")
}

// Clone returns a deep copy of the backup.
func (b PriorityBackup) Clone() PriorityBackup {
	clone := b
	clone.Metrics = slices.Clone(b.Metrics)
	if b.Policy != nil {
		policy := *b.Policy
		clone.Policy = &policy
	}
	return clone
}
