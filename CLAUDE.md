# CLAUDE.md

This file provides guidance to Claude Code when working with code in this repository.

## Project Overview

LacyLights Test is the **central integration testing hub** for the entire LacyLights ecosystem. Unlike other repositories that contain unit tests for their own code, this repository validates cross-repository integration, API contracts, and end-to-end behavior.

**Role in LacyLights Ecosystem:**
- Validates how components work together across repositories
- Tests API contracts between services (GraphQL, WebSocket)
- Ensures DMX output correctness
- Tests performance under load

**This is NOT a unit test repository.** Unit tests live in each component's own repo. Two exceptions: the workflow shared by every repo (see "Exception: shared workflows" below), and this repo's own `pkg/` test helpers, which have unit tests (`make test-pkg`).

## Development Commands

### Testing
```bash
make test                # Run all tests
make test-contracts      # Run API contract tests
make test-dmx            # Run DMX behavior tests
make test-fade           # Run fade behavior tests
make test-artnet         # Run dmx, fade, effects; needs a server sending Art-Net to 127.0.0.1; any skip fails
make test-preview        # Run preview mode tests
make test-settings       # Run settings contract tests
make test-dataexport     # Run CSV/XLSX data export contract tests
make test-integration    # Run integration tests
make test-workflows      # Test the shared claude-inline-review workflow and the Art-Net job (no server)
make test-pkg            # Unit tests for the shared pkg/ helpers (no server)
make check-workflow-drift # Local: known checked-out repos' copies match (fetch first)
make test-distribution   # Run S3 distribution tests
```

### Building
```bash
make build               # Build test binaries
make clean               # Remove build artifacts
```

### Server Management
```bash
make start-go-server     # Start lacylights-go server in background
make stop-go-server      # Stop the server
make wait-for-server     # Wait for server to be ready
```

### Linting
```bash
make lint                # Run Go linters
```

## Architecture

### Directory Structure

```
lacylights-test/
├── contracts/           # API contract tests
│   ├── api/            # GraphQL API contracts
│   ├── crud/           # CRUD operation tests
│   ├── dataexport/     # CSV/XLSX data export contract tests
│   ├── dmx/            # DMX output behavior tests
│   ├── fade/           # Fade curve and timing tests
│   ├── importexport/   # Import/export contract tests
│   ├── ofl/            # Open Fixture Library import tests
│   ├── playback/       # Cue list playback tests
│   ├── preview/        # Preview session tests
│   └── settings/       # System settings tests
├── integration/         # Cross-repo integration tests (future)
│   └── workflows/      # GitHub workflow tests (no server)
│       ├── inlinereview/ # Shared claude-inline-review setup step
│       └── artnetjob/    # This repo's artnet-contracts job, its script and the test-ci package split
├── e2e/                # End-to-end tests (future)
├── stress/             # Performance tests (future)
├── pkg/                # Shared test utilities
│   ├── artnet/         # Art-Net packet capture
│   ├── graphql/        # GraphQL HTTP client
│   └── websocket/      # WebSocket client
└── docs/
    └── TESTING_PLAN.md # Strategic testing roadmap
```

### Key Technologies

- **Go**: Test implementation language
- **GraphQL Client**: HTTP client for API testing
- **Art-Net Receiver**: UDP packet capture for DMX validation
- **WebSocket Client**: Subscription testing

## Important Patterns

### Multi-Repository Context Required

**CRITICAL**: Most tests require understanding code from OTHER repositories:

| When testing | Read code from |
|--------------|----------------|
| GraphQL API contracts | lacylights-go (schema, resolvers) |
| Frontend integration | lacylights-fe (queries, mutations) |
| MCP tool execution | lacylights-mcp (tool definitions) |
| DMX output correctness | lacylights-go (fade engine) |

**Use the Explore agent** to read code from other repos before writing tests.

### Test Scope Decision

**Question:** "Does this test cross repository boundaries?"
- **YES** → Belongs here (integration, contract, E2E)
- **NO** → Belongs in the component's own repo (unit test)

**Exception: shared workflows.** `integration/workflows/` tests `.github/workflows/claude-inline-review.yml`, which is
identical in every LacyLights repo. Its setup-step tests are unit-style, but the workflow belongs to all repos,
so it's tested once here. A local, opt-in check (`make check-workflow-drift`; CI can't run it) also compares
origin/main copies: each known repo that is checked out next to this one must have an identical copy, and
other lacylights checkouts are compared if they have one. The shell has to stay inline in the workflow: a script file could be changed by a PR and
would run before the step that holds the Claude token. `integration/workflows/artnetjob/` also holds unit-style
tests, for this repo's own Art-Net CI job: the `test-ci` package split, `scripts/run-artnet-contracts.sh`, and
the `artnet-contracts` job's loopback guard.

### GraphQL Client Usage
```go
client := graphql.NewClient("http://localhost:4001/graphql")
var resp struct {
    Project struct {
        ID   string
        Name string
    }
}
err := client.Query(ctx, `query { project(id: "...") { id name } }`, nil, &resp)
```

### Art-Net Capture
```go
receiver := artnet.NewReceiver(":6454")
frames := receiver.CaptureFrames(ctx, 5*time.Second)
// frames contains all DMX packets received
```

### Test Isolation
- Each test creates its own data
- Tests clean up after themselves
- No dependencies between tests
- Use descriptive test names

## Testing Guidelines

### Contract Tests (`contracts/`)
- Validate API behavior matches expectations
- Test GraphQL schema contracts
- Verify DMX output correctness
- Black-box testing (external behavior, not internals)

### Integration Tests (`integration/`)
- Test cross-repo data flow
- Validate component interactions
- Test error propagation
- System-level behavior

### Writing New Tests
1. **Read the actual code** being tested (in other repos)
2. **Understand the contract** between components
3. **Identify edge cases** from implementation
4. **Consider failure modes** (network errors, race conditions)
5. **Allow timing tolerance** where appropriate (DMX: ±1 frame at 44Hz)

## CI/CD

| Workflow | File | Purpose |
|----------|------|---------|
| Test | `test.yml` | Run all tests on PRs and main |
| Art-Net contracts | `test.yml` (job `artnet-contracts`) | Run dmx, fade, effects with Art-Net sent only to loopback (not required yet) |
| Manual | `test.yml` (workflow_dispatch) | Run with specific repo branches |

### Manual Workflow Triggering

Tests can be run against specific branches from multiple repos:
1. Go to GitHub Actions → Test workflow
2. Click "Run workflow"
3. Select branches for each repo
4. Tests validate the branch combination works together

### Art-Net contracts in CI

The `artnet-contracts` job in `test.yml` runs the three packages that read real Art-Net output from the
server: `contracts/dmx`, `contracts/fade` and `contracts/effects`. It is **not a required check yet**.

Three safety layers keep its Art-Net packets on the runner:
1. **Loopback guard.** Before the server starts, a firewall rule (`iptables` and `ip6tables`, tagged
   `lacylights-artnet-guard`) drops any Art-Net packet (UDP 6454) that is not headed to loopback. At the end,
   the job reads the rule's drop counter and fails if the rule is missing or dropped any packet.
2. **Server settings.** The server runs with `ARTNET_BROADCAST=127.0.0.1` and a fresh database, so no saved
   setting can point it somewhere else.
3. **Preflight.** Before any test runs, `scripts/run-artnet-contracts.sh` asks the server's `systemInfo` and
   stops unless it reports `artnetEnabled=true` and `artnetBroadcastAddress=127.0.0.1`.

Any skipped test fails the job, and so does a run where no test passed. A skip there means the tests did
not really check anything.

The Art-Net package list is defined once in the Makefile as `ARTNET_CONTRACT_PKGS`. `make test-ci` runs
every other contract package, found with `go list`, so a new contract package runs there automatically.
If a new package needs Art-Net output, add it to `ARTNET_CONTRACT_PKGS`.

To run it locally, start a server with `ARTNET_ENABLED=true ARTNET_BROADCAST=127.0.0.1` and a fresh
database, then run `make test-artnet GO_SERVER_URL=http://localhost:<port>/graphql`. Never point a test
server at a real lighting network.

## Configuration

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `GRAPHQL_ENDPOINT` | `http://localhost:4001/graphql` | Backend URL |
| `GO_SERVER_URL` | (alias for above) | Alternative name |
| `ARTNET_LISTEN_PORT` | `6454` | Art-Net UDP port |

## Related Repositories

| Repository | What to Read |
|------------|--------------|
| [lacylights-go](https://github.com/bbernstein/lacylights-go) | GraphQL schema, resolvers, fade engine |
| [lacylights-fe](https://github.com/bbernstein/lacylights-fe) | Actual queries/mutations used by UI |
| [lacylights-mcp](https://github.com/bbernstein/lacylights-mcp) | MCP tool definitions |
| [lacylights-terraform](https://github.com/bbernstein/lacylights-terraform) | Distribution infrastructure configuration |
| [lacylights-rpi](https://github.com/bbernstein/lacylights-rpi) | Raspberry Pi production platform |
| [lacylights-mac](https://github.com/bbernstein/lacylights-mac) | macOS production platform |

## Important Notes

- Tests assume lacylights-go server is running and accessible
- DMX tests require Art-Net enabled on the server
- WebSocket tests connect to the server's subscription endpoint
- **Always read `docs/TESTING_PLAN.md`** before adding new test categories

## Common Pitfalls

**Avoid:**
- Writing tests without reading the code being tested
- Testing implementation details (internal state, private functions), except the shared-workflow tests described under "Exception: shared workflows" and the unit tests of this repo's own `pkg/` helpers (`make test-pkg`)
- Making tests depend on each other
- Hardcoded values without explanation
- Skipping error case testing
- Flaky tests (timing-dependent without tolerance)

**Do:**
- Read actual code in other repos
- Test contracts and observable behavior
- Make tests independent and isolated
- Use descriptive names and constants
- Test error propagation and edge cases
- Allow timing tolerance where appropriate

## Test Completeness Checklist

When writing a new test:
- [ ] Test name clearly describes what's being validated
- [ ] Includes happy path AND error cases
- [ ] Creates own data, cleans up after
- [ ] Validates behavior, not implementation (except the shared-workflow tests, see "Exception: shared workflows", and the `pkg/` helper unit tests)
- [ ] Clear assertions with helpful error messages
- [ ] Comments document the contract being validated
- [ ] Added to appropriate Make target
