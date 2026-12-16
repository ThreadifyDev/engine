# Testing Guide for Threadify Go

This document explains how to run and write tests for the Threadify Engine Go implementation.

## Compiled-binary E2E

From the `threadify-go` directory, run:

```sh
make test-e2e
```

This builds `bin/threadify`, launches it from a temporary working directory with
embedded NATS and persistence enabled, and creates a disposable PostgreSQL
container. Docker is required; startup failures fail the test. The binary
initializes the database schema. The process and containers are stopped afterward.
`make test-all` includes this suite.

To check an already running local instance instead:

```sh
THREADIFY_LIVE_DIR=/absolute/path/to/local-instance make test-e2e-live
```

The directory must contain the instance's `config.yaml`, including a direct local
PostgreSQL connection URL and `server.host: 127.0.0.1`. This mode uses the
configured company and creates a temporary service-account key. It preserves
test records for inspection, revokes the temporary key, and writes
`job-verification.json`. The target instance remains running.

The tests in `e2e/` check:

- Combined-process health, authenticated rulebook creation/read, invalid and duplicate rulebooks.
- Rulebook-backed thread execution through entry and terminal steps, with PostgreSQL and GraphQL assertions.
- Automatic entity profile creation from thread references and reuse of the same profile.
- Keyed thread correlation (`threadKey`), multi-system joining, and Python/Go SDK parity.

Identity and entity **type configuration** are seeded as fixtures.
Rulebooks, threads, events, and entity **profiles** are produced through the engine.
The management E2E test also publishes a profile through `POST /v1/profiles/sync`
and reads its Overview through the `entityProfileView` GraphQL query.

The Fused integration test uses the CLI and a local mock Fused server. CI builds
the CLI from the revision pinned in `.github/workflows/engine-ci.yml` and checks
for an explicit pass. To run it locally, set `THREADIFY_E2E_BINARY` and
`THREADIFY_E2E_CLI_BINARY` to the two executable paths and run
`go test -v ./e2e/... -run '^TestFusedIntegrationEndToEnd$' -count=1` from
`threadify-go/tests`.

gRPC event receipts precede asynchronous rulebook validation. The E2E waits
for validated step persistence before advancing a dependent rulebook step.

The `engine/` integration suite below exercises the in-process application with
test services. It complements the compiled-binary E2E suite.

## Running Tests

### Run All Tests
```bash
go test ./...
```

### Run Tests with Coverage
```bash
go test ./... -cover
```

### Run Tests with Detailed Coverage Report
```bash
go test ./... -coverprofile=coverage.out
go tool cover -html=coverage.out
```

### Run Tests for Specific Package
```bash
# Test services only
go test ./internal/service/...

# Test handlers only
go test ./internal/handlers/...

# Test auth and sessions (from threadify-go/shared)
go test ./auth/...
```

### Run Specific Test
```bash
go test ./internal/handlers -run TestSDKRPC
```

### Run Tests in Verbose Mode
```bash
go test -v ./...
```

## Test Structure

Tests are organized alongside the code they test, following Go conventions:

```
internal/
├── service/
│   ├── thread.go
│   ├── thread_lifecycle_test.go  # Tests for thread service lifecycle
│   ├── code_rulebooks.go
│   └── code_rulebooks_test.go    # Tests for code rulebook evaluation
└── handlers/
    ├── rulebooks.go
    ├── rulebooks_test.go         # Tests for rulebook handlers
    ├── sdk_rpc.go
    ├── sdk_rpc_test.go           # Tests for gRPC SDK handler
    ├── thread.go
    └── thread_test.go            # Tests for thread RPC handlers
```

## Test Coverage

### Current Test Files

1. **`internal/handlers/sdk_rpc_test.go` and `internal/handlers/thread_test.go`**
   - Tests gRPC SDK connection handling
   - Tests thread lifecycle (`connect`, `startThread`, `recordThreadEvent`, `closeThread`)
   - Tests authentication requirements
   - Tests error handling

2. **`internal/service/thread_lifecycle_test.go` and `internal/service/code_rulebooks_test.go`**
   - Tests thread completion and graceful shutdown behavior
   - Tests code rulebook version resolution, evaluation, and verdicts

3. **`shared/auth/` (`browser_test.go`, `users_test.go`, `cli_login_test.go`)**
   - Tests browser session cookies, CSRF protection, and API-key exchange
   - Tests Engine-owned user invitations, role/status lifecycle, and CLI login

## Writing Tests

### Test Naming Convention
- Test files: `*_test.go`
- Test functions: `Test<FunctionName>`
- Subtests: Use `t.Run("description", func(t *testing.T) {...})`

### Example Test Structure
```go
func TestServiceMethod(t *testing.T) {
    t.Run("successful case", func(t *testing.T) {
        // Arrange
        service := NewService()
        
        // Act
        result := service.Method()
        
        // Assert
        assert.Equal(t, expected, result)
    })
    
    t.Run("error case", func(t *testing.T) {
        // Test error handling
    })
}
```

### Using Mocks
We use `github.com/stretchr/testify/mock` for mocking dependencies:

```go
type MockDependency struct {
    mock.Mock
}

func (m *MockDependency) Method(arg string) error {
    args := m.Called(arg)
    return args.Error(0)
}

// In test:
mockDep := new(MockDependency)
mockDep.On("Method", "test").Return(nil)
service := NewService(mockDep)
// ... test code ...
mockDep.AssertExpectations(t)
```

## Dependencies

The project uses these testing libraries:
- `github.com/stretchr/testify/assert` - Assertions
- `github.com/stretchr/testify/require` - Required assertions (fail fast)
- `github.com/stretchr/testify/mock` - Mocking framework

## Best Practices

1. **Test Independence**: Each test should be independent and not rely on other tests
2. **Use Table-Driven Tests**: For testing multiple scenarios with similar logic
3. **Mock External Dependencies**: Database and HTTP clients should be mocked
4. **Test Edge Cases**: Empty strings, nil values, boundary conditions
5. **Clear Test Names**: Use descriptive names that explain what is being tested
6. **Arrange-Act-Assert**: Structure tests with clear setup, execution, and verification

## Integration Tests

For integration tests that require a real PostgreSQL connection:

```bash
# Set up test environment
docker-compose -f docker-compose.yml up -d

# Run integration tests (when implemented)
go test -tags=integration ./...

# Clean up
docker-compose down
```

## Continuous Integration

Tests are automatically run on:
- Every pull request
- Every commit to main branch
- Before deployment

Minimum coverage requirement: **80%**

## Troubleshooting

### Tests Fail with "missing go.sum entry"
```bash
go mod tidy
```

### Mock Expectations Not Met
Check that:
1. Mock methods are called with expected arguments
2. `AssertExpectations(t)` is called at the end of the test
3. Arguments match exactly (use `mock.Anything` for flexible matching)

### Race Condition Detected
Run tests with race detector:
```bash
go test -race ./...
```

## Future Test Additions

- [ ] Rulebook service integration tests
- [ ] gRPC SDK handler tests
- [ ] Middleware tests (rate limiting, auth)
- [ ] Database layer tests
- [ ] End-to-end API tests
