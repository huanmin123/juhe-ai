package accounts

import "context"

// ModelActivityReader is called only for an authorized, explicitly opened page.
// It never participates in list summaries or business admission.
type ModelActivityReader func(ctx context.Context, accountID string, revision int64, models []string, paths []ModelActivityPath) (ModelActivity, error)

type ModelActivityPath struct{ Model, Family, Upstream, Mode string }
type RecoverySchedule struct {
	Status     string
	EligibleAt *string
}
type ModelActivity struct {
	Used     map[string]string
	Schedule map[ModelActivityPath]RecoverySchedule
}

func (s *Store) populateActivity(ctx context.Context, id string, revision int64, items []modelHealthModelItem) error {
	models := make([]string, 0, len(items))
	seenModels := make(map[string]struct{}, len(items))
	var paths []ModelActivityPath
	for _, item := range items {
		if item.Model != "" {
			if _, ok := seenModels[item.Model]; !ok {
				seenModels[item.Model] = struct{}{}
				models = append(models, item.Model)
			}
		}
		for _, path := range item.Paths {
			if path.Status == "isolated" && path.RecoveryStatus == "" {
				paths = append(paths, path.activityKey)
			}
		}
	}
	// The activity reader scans the partitioned usage table and reads Redis
	// recovery state. A detail page with no eligible isolated path has nothing
	// to enrich, so avoid that expensive work entirely.
	if len(paths) == 0 {
		return nil
	}
	info, err := s.modelActivity(ctx, id, revision, models, paths)
	if err != nil {
		return err
	}
	for i := range items {
		if used := info.Used[items[i].Model]; used != "" {
			items[i].LastUsedAt = &used
		}
		for j := range items[i].Paths {
			path := &items[i].Paths[j]
			if path.Status != "isolated" || path.RecoveryStatus != "" {
				continue
			}
			if schedule, ok := info.Schedule[path.activityKey]; ok {
				path.RecoveryStatus = schedule.Status
				path.RetryEligibleAt = schedule.EligibleAt
			}
		}
	}
	return nil
}

func (s *Store) SetModelActivityReader(read ModelActivityReader) { s.modelActivity = read }
