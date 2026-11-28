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

func TestContractHandler_GetAllContracts(t *testing.T) {
	tests := []struct {
		name       string
		authIDs    AuthIDs
		setupMock  func(d *MockedEngineHandlers)
		wantStatus int
	}{
		{
			name:    "success",
			authIDs: AuthIDs{UserID: testUserID, CompanyID: testCompanyID},
			setupMock: func(d *MockedEngineHandlers) {
				d.ContractSvc.EXPECT().
					GetAllContracts(gomock.Any(), testCompanyID, gomock.Any(), gomock.Any(), gomock.Any()).
					Return(http.StatusOK, map[string]interface{}{"contracts": []interface{}{}})
			},
			wantStatus: http.StatusOK,
		},
		{
			name:       "unauthorized_no_user_id",
			authIDs:    AuthIDs{CompanyID: testCompanyID},
			setupMock:  func(d *MockedEngineHandlers) {},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:    "service_error",
			authIDs: AuthIDs{UserID: testUserID, CompanyID: testCompanyID},
			setupMock: func(d *MockedEngineHandlers) {
				d.ContractSvc.EXPECT().
					GetAllContracts(gomock.Any(), testCompanyID, gomock.Any(), gomock.Any(), gomock.Any()).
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
			r.GET("/contracts", WithAuthContext(tt.authIDs), h.GetAllContracts)

			w := DoRequest(t, r, http.MethodGet, "/contracts", nil)
			assert.Equal(t, tt.wantStatus, w.Code)
		})
	}
}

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

func TestContractHandler_GetContract(t *testing.T) {
	tests := []struct {
		name       string
		contractID string
		authIDs    AuthIDs
		setupMock  func(d *MockedEngineHandlers)
		wantStatus int
	}{
		{
			name:       "success",
			contractID: testContractID,
			authIDs:    AuthIDs{UserID: testUserID, CompanyID: testCompanyID},
			setupMock: func(d *MockedEngineHandlers) {
				d.ContractSvc.EXPECT().
					GetContract(gomock.Any(), testContractID, testCompanyID, nil).
					Return(http.StatusOK, map[string]string{"id": testContractID})
			},
			wantStatus: http.StatusOK,
		},
		{
			name:       "not_found",
			contractID: "missing_123",
			authIDs:    AuthIDs{UserID: testUserID, CompanyID: testCompanyID},
			setupMock: func(d *MockedEngineHandlers) {
				d.ContractSvc.EXPECT().
					GetContract(gomock.Any(), "missing_123", testCompanyID, nil).
					Return(http.StatusNotFound, map[string]string{"error": "not found"})
			},
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "service_error",
			contractID: testContractID,
			authIDs:    AuthIDs{UserID: testUserID, CompanyID: testCompanyID},
			setupMock: func(d *MockedEngineHandlers) {
				d.ContractSvc.EXPECT().
					GetContract(gomock.Any(), testContractID, testCompanyID, nil).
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
			r.GET("/contracts/:id", WithAuthContext(tt.authIDs), h.GetContract)

			w := DoRequest(t, r, http.MethodGet, "/contracts/"+tt.contractID, nil)
			assert.Equal(t, tt.wantStatus, w.Code)
		})
	}
}
