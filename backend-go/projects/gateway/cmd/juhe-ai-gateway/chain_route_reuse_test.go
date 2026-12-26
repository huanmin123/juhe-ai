package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// 共享模式下每次完整装载都经过 ReadModels。让元数据也始终未命中，
// 可以同时观察选组、取回账户分别读了多少次，避免进程缓存掩盖二读。
type routeReuseMiss struct{}

func (routeReuseMiss) Get(context.Context, string, any) (bool, error)        { return false, nil }
func (routeReuseMiss) Set(context.Context, string, any, time.Duration) error { return nil }
func (routeReuseMiss) Clear(context.Context) error                           { return nil }

type routeReuseModels struct {
	w1hReadModels
	accessReads, loads []string
	load               func(group string, n int) ([]gatewayruntimecache.OpenAIAccountSecret, error)
}

func (m *routeReuseModels) ResolveGroupUsageAccessMetadata(_ context.Context, group, caller string) (*gatewayruntimecache.GroupUsageAccessMetadata, error) {
	m.accessReads = append(m.accessReads, group)
	if m.groupAccess != nil {
		return m.groupAccess, nil
	}
	return &gatewayruntimecache.GroupUsageAccessMetadata{
		GroupAccessType: gatewayruntimecache.GroupAccessTypeOwner, GroupOwnerSystemAccountID: caller,
	}, nil
}

func (m *routeReuseModels) ListOpenAIAccountsForGroupResult(_ context.Context, group, caller string, opts gatewayruntimecache.OpenAIAccountsForGroupOptions) (gatewayruntimecache.OpenAIAccountsForGroupResult, error) {
	if caller != "caller" || opts.RequestedModel != "gpt-test" || opts.RequestedEndpointFamily != gatewayrouting.EndpointFamilyChatCompletions {
		return gatewayruntimecache.OpenAIAccountsForGroupResult{}, errors.New("unexpected route scope")
	}
	m.loads = append(m.loads, group)
	accounts, err := m.load(group, len(m.loads))
	return gatewayruntimecache.OpenAIAccountsForGroupResult{Accounts: accounts}, err
}

func (m *routeReuseModels) resolver(t *testing.T) *chainRouteResolver {
	t.Helper()
	cache, err := gatewayruntimecache.New(m, gatewayruntimecache.Options{
		Shared: gatewayruntimecache.SharedCacheNamespaceFunc(func(string) gatewayruntimecache.SharedCache { return routeReuseMiss{} }),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cache.Close)
	return &chainRouteResolver{
		cache:  cache,
		normal: gatewayrouting.NewNormalModelRouteService(chainRoutingCache{cache: cache}, chainCapabilityFilter{}),
	}
}

func routeReuseInput(groups ...string) gatewaypreauth.NormalRouteInput {
	key := &gatewayruntimecache.GatewayAPIKeyRow{ID: "key", SystemAccountID: "caller", Status: "active"}
	for _, group := range groups {
		key.GroupBindings = append(key.GroupBindings, gatewayruntimecache.GatewayAPIKeyGroupBindingRow{
			ID: group, GroupID: group, Status: "active", GroupEnabled: 1, SystemAccountID: key.SystemAccountID,
		})
	}
	return gatewaypreauth.NormalRouteInput{Req: routeRequest("gpt-test"), APIKeyRecord: key}
}

func routeReuseOwner(id string) gatewayruntimecache.OpenAIAccountSecret {
	return gatewayruntimecache.OpenAIAccountSecret{
		ID: id, SystemAccountID: "caller", GroupOwnerSystemAccountID: "caller", AccountOwnerSystemAccountID: "caller",
		GroupAccessType: gatewayruntimecache.GroupAccessTypeOwner, AccountAccessType: gatewayruntimecache.AccountAccessTypeOwner,
		Status: gatewayruntimecache.AccountStatusActive, SupportedModels: []string{"gpt-test"}, APIKey: "fixture",
	}
}

func TestChainRouteReuseSkippedWithoutSelector(t *testing.T) {
	resolver := &chainRouteResolver{normal: &gatewayrouting.NormalModelRouteService{}}
	got, err := resolver.ResolveNormalGatewayModelRoute(t.Context(), gatewaypreauth.NormalRouteInput{})
	if err != nil || got.Outcome != gatewayrouting.NormalRouteOutcomeSkipped || got.Reason != gatewayrouting.SkipReasonMissingRequestedModel {
		t.Fatalf("expected skipped for no model, got %s, %s, %v", got.Outcome, got.Reason, err)
	}
}

func TestChainRouteReuseOwnerSelection(t *testing.T) {
	models := &routeReuseModels{}
	first, other, last := routeReuseOwner("z"), routeReuseOwner("other"), routeReuseOwner("a")
	other.SupportedModels = []string{"different"}
	models.load = func(group string, _ int) ([]gatewayruntimecache.OpenAIAccountSecret, error) {
		if group == "skip" {
			return []gatewayruntimecache.OpenAIAccountSecret{other}, nil
		}
		return []gatewayruntimecache.OpenAIAccountSecret{first, other, last}, nil
	}
	resolver := models.resolver(t)
	input := routeReuseInput("skip", "selected")
	for _, key := range []string{"first", "rotated"} {
		first.APIKey = key
		result, err := resolver.ResolveNormalGatewayModelRoute(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		if result.GroupID != "selected" || result.GroupAccess == nil || result.GroupAccess.GroupOwnerSystemAccountID != "caller" ||
			!slices.Equal(accountSecretIDs(result.Accounts), []string{"z", "a"}) || result.Accounts[0].APIKey != key {
			t.Fatalf("wrong scope, order or stale credentials: group=%s ids=%v", result.GroupID, accountSecretIDs(result.Accounts))
		}
		result.Accounts[0].SupportedModels[0] = "mutated"
	}
	want := []string{"skip", "selected", "skip", "selected"}
	if !slices.Equal(models.loads, want) || !slices.Equal(models.accessReads, want) {
		t.Fatalf("loads=%v access=%v want=%v", models.loads, models.accessReads, want)
	}
}

func TestChainRouteReuseRequiresFreshRead(t *testing.T) {
	for _, scenario := range []string{"authorized-group", "authorized-account", "different-owner", "source", "mixed", "super"} {
		t.Run(scenario, func(t *testing.T) {
			models := &routeReuseModels{}
			input := routeReuseInput("g")
			a := routeReuseOwner("a")
			switch scenario {
			case "authorized-group":
				models.groupAccess = &gatewayruntimecache.GroupUsageAccessMetadata{
					GroupAccessType: gatewayruntimecache.GroupAccessTypeAuthorized, GroupOwnerSystemAccountID: "other",
				}
			case "authorized-account":
				a.AccountAccessType = gatewayruntimecache.AccountAccessTypeAccountAuthorized
				a.AccountAuthorizationID = stringPtr("grant")
			case "different-owner":
				a.AccountOwnerSystemAccountID = "other"
			case "source":
				a.CredentialSourceAccountID = stringPtr("source")
			case "super":
				input.APIKeyRecord.GroupBindings[0].GroupKind = gatewayrouting.GroupKindSuper
				input.APIKeyRecord.GroupBindings[0].MemberGroupIDs = []string{"member"}
			}
			models.load = func(_ string, n int) ([]gatewayruntimecache.OpenAIAccountSecret, error) {
				if n == 1 {
					if scenario == "mixed" {
						other := routeReuseOwner("other")
						other.SupportedModels = []string{"different"}
						other.AccountAccessType = gatewayruntimecache.AccountAccessTypeAccountAuthorized
						return []gatewayruntimecache.OpenAIAccountSecret{a, other}, nil
					}
					return []gatewayruntimecache.OpenAIAccountSecret{a}, nil
				}
				return nil, nil // 撤权或冷却后，重读已无候选。
			}
			result, err := models.resolver(t).ResolveNormalGatewayModelRoute(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			if len(models.loads) != 2 || len(result.Accounts) != 1 || result.Accounts[0].APIKey != "" {
				t.Fatalf("must not carry credentials through revocation: loads=%v ids=%v", models.loads, accountSecretIDs(result.Accounts))
			}
		})
	}
}

func TestChainRouteReuseReloadAfterCooldown(t *testing.T) {
	models := &routeReuseModels{}
	a := routeReuseOwner("a")
	models.load = func(group string, _ int) ([]gatewayruntimecache.OpenAIAccountSecret, error) {
		if group == "next" {
			return []gatewayruntimecache.OpenAIAccountSecret{routeReuseOwner("b")}, nil
		}
		return []gatewayruntimecache.OpenAIAccountSecret{a}, nil
	}
	resolver := models.resolver(t)
	input := routeReuseInput("g", "next")
	for _, want := range []string{"g", "next"} {
		result, err := resolver.ResolveNormalGatewayModelRoute(context.Background(), input)
		if err != nil || result.GroupID != want {
			t.Fatalf("group=%s want=%s err=%v", result.GroupID, want, err)
		}
		a.Status = gatewayruntimecache.AccountStatusTemporaryUnavailable
	}
	models.load = func(string, int) ([]gatewayruntimecache.OpenAIAccountSecret, error) {
		return nil, context.Canceled
	}
	result, err := resolver.ResolveNormalGatewayModelRoute(context.Background(), input)
	if !errors.Is(err, context.Canceled) || len(result.Accounts) != 0 {
		t.Fatalf("lost cancellation or reused stale accounts: err=%v ids=%v", err, accountSecretIDs(result.Accounts))
	}
}
