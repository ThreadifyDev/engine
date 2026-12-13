package app

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nats-io/nats.go"
	"github.com/threadify/engine/internal/domain"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
	sharedauth "threadify-go/shared/auth"
)

type threadPermissionReader interface {
	GetThreadWithPermissionCheck(ctx context.Context, threadID, companyID string) (*domain.Thread, error)
}

// threadEvents streams invalidation signals only. The viewer fetches thread
// data through GraphQL, which applies its normal field-level permissions.
func threadEvents(threadRepo threadPermissionReader, broker *nats.Conn) gin.HandlerFunc {
	return func(c *gin.Context) {
		threadID, ok := authorizeThreadEventsRequest(c, threadRepo)
		if !ok {
			return
		}
		sub, updates, overflow, err := subscribeThreadUpdates(c.Request.Context(), broker, threadID)
		if err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		defer sub.Unsubscribe()
		// The server's ordinary 30-second write deadline would otherwise force
		// healthy EventSource connections to reconnect every 30 seconds.
		if err := http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{}); err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		streamThreadEvents(c, broker, updates, overflow)
	}
}

func authorizeThreadEventsRequest(c *gin.Context, threadRepo threadPermissionReader) (string, bool) {
	threadID := c.Param("id")
	companyID := c.GetString(sharedauth.CtxCompanyID)
	if companyID == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return "", false
	}
	thread, err := threadRepo.GetThreadWithPermissionCheck(c.Request.Context(), threadID, companyID)
	if err != nil || thread == nil {
		c.AbortWithStatus(http.StatusNotFound)
		return "", false
	}
	return threadID, true
}

func subscribeThreadUpdates(ctx context.Context, broker *nats.Conn, threadID string) (*nats.Subscription, chan []byte, *atomic.Bool, error) {
	updates := make(chan []byte, 256)
	var overflow atomic.Bool
	sub, err := broker.Subscribe(natsrepo.ThreadUpdateSubject(threadID), func(msg *nats.Msg) {
		select {
		case updates <- msg.Data:
		default:
			overflow.Store(true)
		}
	})
	if err != nil {
		return nil, nil, nil, err
	}
	flushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = broker.FlushWithContext(flushCtx)
	cancel()
	if err != nil {
		_ = sub.Unsubscribe()
		return nil, nil, nil, err
	}
	return sub, updates, &overflow, nil
}

func streamThreadEvents(c *gin.Context, broker *nats.Conn, updates <-chan []byte, overflow *atomic.Bool) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache, no-transform")
	c.Header("X-Accel-Buffering", "no")
	c.Header("Connection", "keep-alive")
	fmt.Fprint(c.Writer, "retry: 5000\nevent: ready\ndata: {}\n\n")
	c.Writer.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	// Reconnect periodically so revocation and browser-session expiry are checked.
	maxSession := time.NewTimer(5 * time.Minute)
	defer maxSession.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-maxSession.C:
			return
		case <-heartbeat.C:
			if !broker.IsConnected() {
				return
			}
			fmt.Fprint(c.Writer, ": keepalive\n\n")
		case data := <-updates:
			writeThreadUpdateSSE(c, data, overflow.Swap(false))
		}
		c.Writer.Flush()
	}
}

func writeThreadUpdateSSE(c *gin.Context, data []byte, overflowed bool) {
	if overflowed {
		fmt.Fprint(c.Writer, "event: update\ndata: {\"type\":\"resync\"}\n\n")
		return
	}
	fmt.Fprintf(c.Writer, "event: update\ndata: %s\n\n", data)
}
