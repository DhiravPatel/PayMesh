package all

import (
	"github.com/paymesh/paymesh/adapters/sandbox"
)

// The sandbox adapter needs runtime wiring (its store and the core's webhook pipeline), so it
// is not registered by an init function: the core builds it with NewSandbox and adds it to
// the adapter list when the sandbox is enabled. These aliases let the core use it without
// importing provider packages (REQ-ARC-003).
type (
	// SandboxConfig configures the sandbox adapter.
	SandboxConfig = sandbox.Config
	// Sandbox is the sandbox adapter (simulator pages, clock, Tick).
	Sandbox = sandbox.Adapter
	// SandboxObject is a simulated object shown on simulator pages.
	SandboxObject = sandbox.SimObject
	// SandboxDeliverFunc hands simulated webhooks to the inbound pipeline.
	SandboxDeliverFunc = sandbox.DeliverFunc
	// SandboxConnFunc resolves a connection for the sandbox.
	SandboxConnFunc = sandbox.ConnFunc
	// SandboxMagicValue is one row of the sandbox magic-value table (12.2.2, 12.2.3).
	SandboxMagicValue = sandbox.MagicValue
)

// Sandbox errors.
var (
	ErrSandboxNotFound = sandbox.ErrNotFound
	ErrSandboxAction   = sandbox.ErrAction
	// ErrSandboxQRClosed: a sandbox UPI QR code that closed (paid or expired on the sandbox clock).
	ErrSandboxQRClosed = sandbox.ErrQRClosed
	// ErrSandboxVAClosed: a sandbox virtual account that closed (expired on the sandbox clock).
	ErrSandboxVAClosed = sandbox.ErrVAClosed
)

// Sandbox header names.
const (
	SandboxSignatureHeader = sandbox.HeaderSignature
	SandboxTimestampHeader = sandbox.HeaderTimestamp
	// SandboxScenarioHeader selects a named sandbox scenario on a create request.
	SandboxScenarioHeader = sandbox.HeaderScenario
)

// NewSandbox builds the sandbox adapter.
func NewSandbox(cfg SandboxConfig) *Sandbox { return sandbox.New(cfg) }

// SandboxSign signs a simulated webhook body (tests and load tools).
func SandboxSign(secret []byte, timestamp string, body []byte) string {
	return sandbox.Sign(secret, timestamp, body)
}

// SandboxScenarios lists the named sandbox scenarios.
func SandboxScenarios() map[string]string { return sandbox.Scenarios() }

// SandboxMagicValues returns a copy of the sandbox magic-value table (magic amounts, VPAs,
// refund amounts, the scenario header and the profile settings).
func SandboxMagicValues() []SandboxMagicValue { return sandbox.MagicValues() }

// Sandbox magic-value triggers (SandboxMagicValue.Trigger).
const (
	SandboxTriggerAmount       = sandbox.TriggerAmount
	SandboxTriggerVPA          = sandbox.TriggerVPA
	SandboxTriggerRefundAmount = sandbox.TriggerRefundAmount
	SandboxTriggerHeader       = sandbox.TriggerHeader
	SandboxTriggerScenario     = sandbox.TriggerScenario
	SandboxTriggerProfile      = sandbox.TriggerProfile
)
