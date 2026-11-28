package handlers

import (
	"net/http"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
)

const (
	testUserID     = "user_123"
	testCompanyID  = "comp_456"
	testContractID = "contract_789"
)

func TestContractHandler_CreateContract(t *testing.T) {
	validSource := `module.exports = { name: "test_contract", rules: [] };`

	tests := []struct {
		name       string
		authIDs    AuthIDs
		body       string
		setupMock  func(d *MockedEngineHandlers)
		wantStatus int
	}{
		{
			name:    "success",
			authIDs: AuthIDs{UserID: testUserID, CompanyID: testCompanyID},
			body:    validSource,
			setupMock: func(d *MockedEngineHandlers) {
				d.ContractSvc.EXPECT().
					CreateContract(gomock.Any(), testUserID, testCompanyID, testUserID, gomock.Any()).
					Return(http.StatusOK, map[string]string{"id": testContractID})
			},
			wantStatus: http.StatusOK,
		},
		{
			name:       "missing_company_id",
			authIDs:    AuthIDs{UserID: testUserID},
			body:       validSource,
			setupMock:  func(d *MockedEngineHandlers) {},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:    "service_error",
			authIDs: AuthIDs{UserID: testUserID, CompanyID: testCompanyID},
			body:    validSource,
			setupMock: func(d *MockedEngineHandlers) {
				d.ContractSvc.EXPECT().
					CreateContract(gomock.Any(), testUserID, testCompanyID, testUserID, gomock.Any()).
					Return(http.StatusInternalServerError, map[string]string{"error": "internal error"})
			},
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := NewMockedEngineHandlers(t)
			tt.setupMock(d)

			h := NewContractHandler(d.ContractSvc, d.Logger)
			r := SetupTestRouter()
			r.POST("/contracts", WithAuthContext(tt.authIDs), h.CreateContract)

			w := DoRequest(t, r, http.MethodPost, "/contracts", tt.body)
			assert.Equal(t, tt.wantStatus, w.Code)
		})
	}
}
