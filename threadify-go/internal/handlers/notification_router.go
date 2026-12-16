package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/metrics"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
)

type ClientSubscription struct {
	StepName     string
	RulebookName string
	EventTypes   []string
}

type Session struct {
	ID            string
	OwnerID       string
	MaxInFlight   int
	Conn          domain.SDKConnection
	Subscriptions map[string]*ClientSubscription
	mu            sync.RWMutex
	sendMu        domain.SDKMutex
}

type NotificationRouter struct {
	nc                 *nats.Conn
	js                 jetstream.JetStream
	sessions           map[string]*Session
	consumers          map[string]jetstream.Consumer
	sessionsByOwner    map[string][]string
	subscriptionIndex  map[string]map[string][]string
	ownerContexts      map[string]context.Context
	ownerCancels       map[string]context.CancelFunc
	ownerConsumerCount map[string]int
	mu                 sync.RWMutex
	ctx                context.Context
	cancel             context.CancelFunc
	natsConfig         *config.NATSConfig
	logger             *zap.Logger
}

func NewNotificationRouter(nc *nats.Conn, natsConfig *config.NATSConfig, logger *zap.Logger) (*NotificationRouter, error) {
	js, err := jetstream.New(nc)
	if err != nil {
		return nil, fmt.Errorf("create jetstream context: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())

	if _, err = js.Stream(ctx, natsConfig.StreamName); err != nil {
		cancel()
		return nil, fmt.Errorf("notifications stream not found: %w", err)
	}

	return &NotificationRouter{
		nc:                 nc,
		js:                 js,
		sessions:           make(map[string]*Session),
		consumers:          make(map[string]jetstream.Consumer),
		sessionsByOwner:    make(map[string][]string),
		subscriptionIndex:  make(map[string]map[string][]string),
		ownerContexts:      make(map[string]context.Context),
		ownerCancels:       make(map[string]context.CancelFunc),
		ownerConsumerCount: make(map[string]int),
		ctx:                ctx,
		cancel:             cancel,
		natsConfig:         natsConfig,
		logger:             logger,
	}, nil
}

func (r *NotificationRouter) HandleConnect(sessionID, ownerID string, maxInFlight int, conn domain.SDKConnection, connMutex domain.SDKMutex) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.ownerConsumerCount[ownerID] >= 100 {
		metrics.RateLimitExceeded.WithLabelValues(ownerID).Inc()
		return fmt.Errorf("rate limit exceeded: owner %s has 100 active consumers", ownerID)
	}

	r.sessions[sessionID] = &Session{
		ID:            sessionID,
		OwnerID:       ownerID,
		MaxInFlight:   maxInFlight,
		Conn:          conn,
		Subscriptions: make(map[string]*ClientSubscription),
		sendMu:        connMutex,
	}
	r.sessionsByOwner[ownerID] = append(r.sessionsByOwner[ownerID], sessionID)

	if _, exists := r.consumers[ownerID]; !exists {
		consumerName := fmt.Sprintf("owner-%s", ownerID)

		maxAckPending := r.natsConfig.ConsumerMaxAckPending
		if maxAckPending == 0 {
			maxAckPending = maxInFlight
		}

		filterSubjects := []string{
			fmt.Sprintf("%s.%s.>", natsrepo.PrefixNotificationsUser, ownerID),
		}

		consumer, err := r.js.CreateOrUpdateConsumer(r.ctx, r.natsConfig.StreamName, jetstream.ConsumerConfig{
			Name:              consumerName,
			Durable:           consumerName,
			FilterSubjects:    filterSubjects,
			AckPolicy:         jetstream.AckExplicitPolicy,
			MaxAckPending:     maxAckPending,
			AckWait:           time.Duration(r.natsConfig.ConsumerAckWaitSeconds) * time.Second,
			MaxDeliver:        r.natsConfig.ConsumerMaxDeliver,
			DeliverPolicy:     jetstream.DeliverAllPolicy,
			InactiveThreshold: 0,
			Description:       fmt.Sprintf("Owner consumer for %s", ownerID),
		})
		if err != nil {
			return fmt.Errorf("create consumer: %w", err)
		}

		r.consumers[ownerID] = consumer
		r.ownerConsumerCount[ownerID] = 1

		ctx, cancel := context.WithCancel(r.ctx)
		r.ownerContexts[ownerID] = ctx
		r.ownerCancels[ownerID] = cancel

		go r.routeNotificationsForOwner(ownerID)

		metrics.ConsumerCreated.WithLabelValues(ownerID).Inc()
		metrics.ActiveConsumers.WithLabelValues(ownerID).Set(1)
	} else {
		r.updateConsumerMaxAckPending(ownerID) //nolint:errcheck
	}

	return nil
}

func (r *NotificationRouter) HandleDisconnect(sessionID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	session, exists := r.sessions[sessionID]
	if !exists {
		return fmt.Errorf("session not found: %s", sessionID)
	}

	ownerID := session.OwnerID
	delete(r.sessions, sessionID)
	r.sessionsByOwner[ownerID] = slices.DeleteFunc(r.sessionsByOwner[ownerID], func(sid string) bool {
		return sid == sessionID
	})
	r.removeSessionSubscriptionsLocked(ownerID, sessionID)

	if len(r.sessionsByOwner[ownerID]) == 0 {
		r.cleanupOwnerConsumerLocked(ownerID)
	} else {
		r.updateConsumerMaxAckPending(ownerID) //nolint:errcheck
	}

	return nil
}

func (r *NotificationRouter) removeSessionSubscriptionsLocked(ownerID, sessionID string) {
	ownerSubs, exists := r.subscriptionIndex[ownerID]
	if !exists {
		return
	}
	for key, sessionIDs := range ownerSubs {
		remaining := slices.DeleteFunc(sessionIDs, func(sid string) bool { return sid == sessionID })
		if len(remaining) == 0 {
			delete(ownerSubs, key)
		} else {
			ownerSubs[key] = remaining
		}
	}
	if len(ownerSubs) == 0 {
		delete(r.subscriptionIndex, ownerID)
	}
}

func (r *NotificationRouter) cleanupOwnerConsumerLocked(ownerID string) {
	consumerName := fmt.Sprintf("owner-%s", ownerID)
	delete(r.sessionsByOwner, ownerID)

	if cancel := r.ownerCancels[ownerID]; cancel != nil {
		cancel()
	}
	delete(r.ownerContexts, ownerID)
	delete(r.ownerCancels, ownerID)

	if err := r.js.DeleteConsumer(r.ctx, r.natsConfig.StreamName, consumerName); err != nil {
		r.logger.Warn("failed to delete consumer", zap.String("consumer", consumerName), zap.Error(err))
	}

	delete(r.consumers, ownerID)
	r.ownerConsumerCount[ownerID]--

	metrics.ConsumerDeleted.WithLabelValues(ownerID).Inc()
	metrics.ActiveConsumers.WithLabelValues(ownerID).Set(0)
}

func (r *NotificationRouter) HandleSubscribe(sessionID, stepName, rulebook string, eventTypes []string) error {
	r.mu.RLock()
	session, exists := r.sessions[sessionID]
	r.mu.RUnlock()

	if !exists {
		return fmt.Errorf("session not found: %s", sessionID)
	}

	subscriptionKey := buildSubscriptionKey(stepName, rulebook)

	session.mu.Lock()
	if session.Subscriptions == nil {
		session.Subscriptions = make(map[string]*ClientSubscription)
	}
	session.Subscriptions[subscriptionKey] = &ClientSubscription{
		StepName:     stepName,
		RulebookName: rulebook,
		EventTypes:   append([]string{}, eventTypes...),
	}
	session.mu.Unlock()

	r.mu.Lock()
	if r.subscriptionIndex[session.OwnerID] == nil {
		r.subscriptionIndex[session.OwnerID] = make(map[string][]string)
	}
	sessions := r.subscriptionIndex[session.OwnerID][subscriptionKey]
	if !slices.Contains(sessions, sessionID) {
		r.subscriptionIndex[session.OwnerID][subscriptionKey] = append(sessions, sessionID)
	}
	err := r.updateConsumerMaxAckPending(session.OwnerID)
	r.mu.Unlock()

	if err != nil {
		return fmt.Errorf("update consumer: %w", err)
	}
	return nil
}

// HandleUnsubscribe removes only the requested filter. Other filters on the
// same session (or filters belonging to another session) keep delivering.
func (r *NotificationRouter) HandleUnsubscribe(sessionID, stepName, rulebook string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	session := r.sessions[sessionID]
	if session == nil {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	key := buildSubscriptionKey(stepName, rulebook)
	session.mu.Lock()
	delete(session.Subscriptions, key)
	session.mu.Unlock()
	index := r.subscriptionIndex[session.OwnerID]
	if index != nil {
		remaining := slices.DeleteFunc(index[key], func(id string) bool { return id == sessionID })
		if len(remaining) == 0 {
			delete(index, key)
		} else {
			index[key] = remaining
		}
		if len(index) == 0 {
			delete(r.subscriptionIndex, session.OwnerID)
		}
	}
	return nil
}

func (r *NotificationRouter) routeNotificationsForOwner(ownerID string) {
	r.mu.RLock()
	consumer := r.consumers[ownerID]
	ownerCtx := r.ownerContexts[ownerID]
	r.mu.RUnlock()

	if consumer == nil || ownerCtx == nil {
		return
	}

	consumeCtx, err := consumer.Consume(func(msg jetstream.Msg) {
		var notification domain.ValidationNotification
		if err := json.Unmarshal(msg.Data(), &notification); err != nil {
			r.logger.Error("failed to parse notification", zap.Error(err))
			msg.Ack()
			return
		}

		r.mu.RLock()
		matchingSessions := r.getMatchingSessions(ownerID, notification.StepName, notification.RulebookName, string(notification.NotificationType))
		r.mu.RUnlock()

		if len(matchingSessions) == 0 {
			msg.Ack()
			return
		}

		targetSessionID := matchingSessions[rand.Intn(len(matchingSessions))]

		r.mu.RLock()
		targetSession := r.sessions[targetSessionID]
		r.mu.RUnlock()

		if targetSession == nil {
			r.logger.Warn("target session not found", zap.String("session_id", targetSessionID))
			msg.Nak()
			return
		}

		metadata, err := msg.Metadata()
		if err != nil {
			r.logger.Error("failed to get message metadata", zap.Error(err))
			msg.Nak()
			return
		}

		if err := targetSession.sendNotificationWithAckToken(&notification, createAckToken(metadata.Sequence.Stream, msg.Reply())); err != nil {
			r.logger.Warn("failed to send notification", zap.String("session_id", targetSessionID), zap.Error(err))
			msg.Nak()
			return
		}

		metrics.NotificationsSent.WithLabelValues(
			notification.OwnerID,
			notification.StepName,
			notification.RulebookName,
			notification.Status,
		).Inc()
	})
	if err != nil {
		r.logger.Error("failed to start consumer", zap.String("owner_id", ownerID), zap.Error(err))
		return
	}

	<-ownerCtx.Done()
	if consumeCtx != nil {
		consumeCtx.Stop()
	}
}

func (r *NotificationRouter) HandleAck(ackToken string) error {
	sequence, replySubject, err := decodeAckToken(ackToken)
	if err != nil {
		return fmt.Errorf("invalid ACK token: %w", err)
	}

	if err := r.nc.Publish(replySubject, []byte("+ACK")); err != nil {
		r.logger.Error("failed to ACK NATS message", zap.Uint64("seq", sequence), zap.Error(err))
		return fmt.Errorf("ACK NATS message: %w", err)
	}

	metrics.NotificationsAcked.WithLabelValues("unknown").Inc()
	return nil
}

func (r *NotificationRouter) Start() error {
	return nil
}

func (r *NotificationRouter) Stop() error {
	r.cancel()
	return nil
}

// SendMessage is the only method that should be used for SDK session writes.
func (s *Session) SendMessage(message interface{}) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return s.Conn.WriteJSON(message)
}

func (c *Session) sendNotificationWithAckToken(notification *domain.ValidationNotification, ackToken string) error {
	wire := dto.ValidationNotification{
		NotificationID:   notification.NotificationID,
		ThreadID:         notification.ThreadID,
		StepID:           notification.StepID,
		StepName:         notification.StepName,
		OwnerID:          notification.OwnerID,
		RulebookName:     notification.RulebookName,
		Source:           string(notification.Source),
		NotificationType: string(notification.NotificationType),
		StepStatus:       notification.StepStatus,
		Status:           notification.Status,
		ViolationType:    notification.ViolationType,
		Severity:         notification.Severity,
		Message:          notification.Message,
		Details:          notification.Details,
		Timestamp:        notification.Timestamp,
	}
	return c.SendMessage(map[string]interface{}{
		"action":       "notification",
		"ackToken":     ackToken,
		"notification": wire,
	})
}

func buildSubscriptionKey(stepName, rulebook string) string {
	if rulebook != "" {
		return fmt.Sprintf("%s@%s", stepName, rulebook)
	}
	return fmt.Sprintf("%s@*", stepName)
}

func (r *NotificationRouter) getMatchingSessions(ownerID, stepName, rulebook, notificationType string) []string {
	if rulebook == "" {
		rulebook = "global"
	}
	specificKey := buildSubscriptionKey(stepName, rulebook)
	wildcardKey := buildSubscriptionKey(stepName, "")

	keys := []string{specificKey, wildcardKey, buildSubscriptionKey("global", "")}
	result := make([]string, 0)
	seen := make(map[string]bool)
	for _, key := range keys {
		for _, sessionID := range r.subscriptionIndex[ownerID][key] {
			if seen[sessionID] {
				continue
			}
			session := r.sessions[sessionID]
			if session == nil {
				continue
			}
			session.mu.RLock()
			sub := session.Subscriptions[key]
			matches := sub != nil && eventTypeMatches(sub.EventTypes, notificationType)
			session.mu.RUnlock()
			if matches {
				seen[sessionID] = true
				result = append(result, sessionID)
			}
		}
	}

	return result
}

func (r *NotificationRouter) calculateMaxAckPending(ownerID string) int {
	total := 0
	for _, sessionID := range r.sessionsByOwner[ownerID] {
		if session := r.sessions[sessionID]; session != nil {
			total += session.MaxInFlight
		}
	}
	if total == 0 {
		return 10
	}
	return total
}

func (r *NotificationRouter) updateConsumerMaxAckPending(ownerID string) error {
	maxAckPending := r.natsConfig.ConsumerMaxAckPending
	if maxAckPending == 0 {
		maxAckPending = r.calculateMaxAckPending(ownerID)
	}

	_, err := r.js.UpdateConsumer(r.ctx, r.natsConfig.StreamName, jetstream.ConsumerConfig{
		Name:    fmt.Sprintf("owner-%s", ownerID),
		Durable: fmt.Sprintf("owner-%s", ownerID),
		FilterSubjects: []string{
			fmt.Sprintf("%s.%s.>", natsrepo.PrefixNotificationsUser, ownerID),
		},
		AckPolicy:         jetstream.AckExplicitPolicy,
		MaxAckPending:     maxAckPending,
		AckWait:           time.Duration(r.natsConfig.ConsumerAckWaitSeconds) * time.Second,
		MaxDeliver:        r.natsConfig.ConsumerMaxDeliver,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		InactiveThreshold: 0,
	})
	return err
}

func eventTypeMatches(subscribed []string, notificationType string) bool {
	if len(subscribed) == 0 {
		return true
	}
	nt := strings.Trim(notificationType, ".")
	for _, raw := range subscribed {
		et := strings.Trim(raw, ".")
		if et == "" {
			continue
		}
		if et == "*" || (strings.HasSuffix(et, ".*") && strings.HasPrefix(nt, strings.TrimSuffix(et, "*"))) {
			return true
		}
		if nt == et {
			return true
		}
		if strings.HasPrefix(nt, et+".") {
			return true
		}
	}
	return false
}

func createAckToken(sequence uint64, replySubject string) string {
	return base64.URLEncoding.EncodeToString([]byte(strconv.FormatUint(sequence, 10) + ":" + replySubject))
}

func decodeAckToken(token string) (uint64, string, error) {
	decoded, err := base64.URLEncoding.DecodeString(token)
	if err != nil {
		return 0, "", fmt.Errorf("invalid token encoding: %w", err)
	}
	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 {
		return 0, "", fmt.Errorf("invalid token format")
	}
	sequence, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("invalid sequence: %w", err)
	}
	if !strings.HasPrefix(parts[1], "$JS.ACK.") {
		return 0, "", fmt.Errorf("invalid ack reply subject")
	}
	return sequence, parts[1], nil
}
