package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestProxyThreadifyUpgradeRequiresBothAcknowledgements(t *testing.T) {
	router := gin.New()
	router.POST("/billing/plan/upgrade", proxyThreadifyUpgrade)
	for _, body := range []string{
		`{}`,
		`{"plan":"dev","acknowledge_reprovision":true,"acknowledge_no_downgrade":true}`,
		`{"plan":"scale-up","acknowledge_reprovision":false,"acknowledge_no_downgrade":true}`,
		`{"plan":"scale-up","acknowledge_reprovision":true,"acknowledge_no_downgrade":false}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/billing/plan/upgrade", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("body %s: got %d, want 400", body, response.Code)
		}
	}
}

func TestProxyThreadifyCancelRequiresAcknowledgement(t *testing.T) {
	router := gin.New()
	router.POST("/billing/plan/cancel", proxyThreadifyCancel)
	for _, body := range []string{
		`{}`,
		`{"acknowledge_instance_deletion":false}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/billing/plan/cancel", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("body %s: got %d, want 400", body, response.Code)
		}
	}
}
