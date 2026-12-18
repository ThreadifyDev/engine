package handlers

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
)

func TestNotificationMatchingCombinesFiltersWithoutDuplicateDeliveries(t *testing.T) {
	specific, wildcard, global := buildSubscriptionKey("paid", "orders"), buildSubscriptionKey("paid", ""), buildSubscriptionKey("global", "")
	router := &NotificationRouter{
		sessions: map[string]*Session{
			"one": {OwnerID: "owner", Subscriptions: map[string]*ClientSubscription{
				specific: {EventTypes: []string{"rule.violated"}},
				wildcard: {EventTypes: []string{"step.success"}},
				global:   {EventTypes: []string{"step.*"}},
			}},
			"two": {OwnerID: "owner", Subscriptions: map[string]*ClientSubscription{wildcard: {EventTypes: []string{"step.success"}}}},
		},
		subscriptionIndex: map[string]map[string][]string{"owner": {
			specific: {"one"}, wildcard: {"one", "two"}, global: {"one"},
		}},
	}
	require.ElementsMatch(t, []string{"one", "two"}, router.getMatchingSessions("owner", "paid", "orders", "step.success"))
	require.Equal(t, []string{"one"}, router.getMatchingSessions("owner", "other", "other", "step.failed"))
	require.Equal(t, []string{"one"}, router.getMatchingSessions("owner", "paid", "orders", "rule.violated"))
	require.Empty(t, router.getMatchingSessions("other-owner", "paid", "orders", "step.success"))
	require.NoError(t, router.HandleUnsubscribe("one", "paid", ""))
	require.NoError(t, router.HandleUnsubscribe("one", "global", ""))
	require.Equal(t, []string{"two"}, router.getMatchingSessions("owner", "paid", "orders", "step.success"))
	require.Equal(t, []string{"one"}, router.getMatchingSessions("owner", "paid", "orders", "rule.violated"))
	require.NoError(t, router.HandleUnsubscribe("one", "paid", "orders"))
	require.NoError(t, router.HandleUnsubscribe("two", "paid", ""))
	require.Empty(t, router.subscriptionIndex)
	require.Error(t, router.HandleUnsubscribe("missing", "paid", ""))
}

func TestConnectRegistersSessionBeforeInitialSubscription(t *testing.T) {
	d := NewMockedEngineHandlers(t)
	d.ThreadSvc.EXPECT().HandleConnect(gomock.Any(), gomock.Any()).Return(&domain.ConnectResponse{
		Action: ActionConnect, Status: StatusSuccess, OwnerID: testUserID, CompanyID: testCompanyID, TeamID: "team",
	})
	gomock.InOrder(
		d.NotificationRouter.EXPECT().HandleConnect("initial", testUserID, 10, gomock.Any(), gomock.Any()).Return(nil),
		d.NotificationRouter.EXPECT().HandleSubscribe("initial", "global", "", []string{"thread.*"}).Return(nil),
	)
	h := NewSDKDispatcher(d.ThreadSvc, d.StepEventSvc, d.InvitationSvc, d.NotificationConsumer, d.NotificationRouter, d.PlanSvc, &config.SDKConfig{MaxInFlightDefault: 10, MaxInFlightMax: 20}, d.Logger)
	session := &SDKSession{sessionID: "initial", conn: &MockSDKConnection{}, ctx: context.Background()}
	msg := map[string]any{"action": ActionConnect, "apiKey": "test-key", "subscribedEvents": []string{"thread.*"}}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	response := h.handleMessage(ActionConnect, msg, raw, session).(*dto.ConnectResponse)
	require.Equal(t, StatusSuccess, response.Status)
}

func TestNotificationMatchingDeliversThreadClosedEvents(t *testing.T) {
	global := buildSubscriptionKey("global", "")
	router := &NotificationRouter{
		sessions: map[string]*Session{
			"exact":    {OwnerID: "owner", Subscriptions: map[string]*ClientSubscription{global: {EventTypes: []string{"thread.closed"}}}},
			"wildcard": {OwnerID: "owner", Subscriptions: map[string]*ClientSubscription{global: {EventTypes: []string{"thread.*"}}}},
			"other":    {OwnerID: "owner", Subscriptions: map[string]*ClientSubscription{global: {EventTypes: []string{"thread.completed"}}}},
		},
		subscriptionIndex: map[string]map[string][]string{"owner": {
			global: {"exact", "wildcard", "other"},
		}},
	}
	require.ElementsMatch(t, []string{"exact", "wildcard"}, router.getMatchingSessions("owner", "global", "orders", "thread.closed"))
}
