package usagestream

import (
	"context"
	"log/slog"
	"testing"

	goredis "github.com/redis/go-redis/v9"
)

type backlogGroupClient struct {
	goredis.UniversalClient
	group goredis.XInfoGroup
}

func (c *backlogGroupClient) XInfoGroups(ctx context.Context, stream string) *goredis.XInfoGroupsCmd {
	cmd := goredis.NewXInfoGroupsCmd(ctx, stream)
	cmd.SetVal([]goredis.XInfoGroup{c.group})
	return cmd
}

func TestStreamBacklogUnavailableAndOverLimit(t *testing.T) {
	c, _, _, client, keys, _ := newStreamTestConsumer(t, nil)
	source := &backlogGroupClient{UniversalClient: client, group: goredis.XInfoGroup{Name: keys.Group, Lag: -1, Pending: 4}}
	c.config.Client = source
	handler := &captureHandler{}
	c.logger = slog.New(handler)
	c.observeBacklog(t.Context())
	if c.Stats().LagTrimmedCount != 1 || c.Stats().BacklogAlertCount != 0 || len(handler.entries) != 1 || handler.entries[0]["event"] != "usage_stream_consumer_lag_trimmed" || handler.entries[0]["backlog"] != nil {
		t.Fatalf("unknown lag: %v", handler.entries)
	}
	source.group.Lag = 25000
	c.observeBacklog(t.Context())
	if c.Stats().BacklogAlertCount != 1 || len(handler.entries) < 2 || handler.entries[1]["backlog"] != int64(25004) {
		t.Fatalf("over limit: %v", handler.entries)
	}
}
