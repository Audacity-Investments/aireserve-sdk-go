package aireserveruntime

// GpuAllocationTerms is the priced configuration shared by a signed quote
// and a machine, fleet or machine cluster. Selection is the original request.
type GpuAllocationTerms struct {
	Kind             string                    `json:"kind"`
	Environment      string                    `json:"environment"`
	Deployment       string                    `json:"deployment"`
	PurchasingModel  string                    `json:"purchasingModel"`
	Region           *string                   `json:"region"`
	Accelerator      *string                   `json:"accelerator"`
	Hardware         GpuHardware               `json:"hardware"`
	Network          GpuNetwork                `json:"network"`
	Storage          *GpuAllocationStorage     `json:"storage"`
	CapacityBasis    string                    `json:"capacityBasis"`
	AvailableNodes   *int                      `json:"availableNodes"`
	ObservedAt       *string                   `json:"observedAt"`
	EstimatedMinutes *float64                  `json:"estimatedMinutes,omitempty"`
	ImageProfile     *GpuImageProfile          `json:"imageProfile,omitempty"`
	Capabilities     GpuAllocationCapabilities `json:"capabilities"`
	Price            GpuAllocationPrice        `json:"price"`
	Selection        GpuSelection              `json:"selection"`
}

// GpuAllocationQuote is a short-lived offer, not a purchase. A quote with a
// ResizeFleetID is only valid for that fleet's current generation.
type GpuAllocationQuote struct {
	GpuAllocationTerms
	QuoteID       string `json:"quoteId"`
	ExpiresAt     string `json:"expiresAt"`
	ResizeFleetID string `json:"resizeFleetId,omitempty"`
}

// LaunchAllocationInput supplies only launch settings for a reviewed QuoteID.
// StartupScript is write-only. Labels are non-sensitive cost tags.
type LaunchAllocationInput struct {
	QuoteID                    string            `json:"quoteId"`
	Name                       string            `json:"name,omitempty"`
	SSHKeyIDs                  []string          `json:"sshKeyIds,omitempty"`
	SSHPublicKey               string            `json:"sshPublicKey,omitempty"`
	StartupScript              string            `json:"startupScript,omitempty"`
	Labels                     map[string]string `json:"labels,omitempty"`
	InterruptionAcknowledged   bool              `json:"interruptionAcknowledged,omitempty"`
	MinimumBillingAcknowledged bool              `json:"minimumBillingAcknowledged,omitempty"`
	IdempotencyKey             string            `json:"-"`
}

// GpuLaunchPrice is the rate accepted on a launch, not metered usage.
type GpuLaunchPrice struct {
	UsdPerHour             string `json:"usdPerHour"`
	TotalRunningUsdPerHour string `json:"totalRunningUsdPerHour"`
	QuotedUsdPerHour       string `json:"quotedUsdPerHour,omitempty"`
}

// GpuNodeActionInput acts on one current member generation. Rebuild and
// replace require explicit acknowledgement that local data may be lost.
type GpuNodeActionInput struct {
	Action               string `json:"action"`
	ExpectedGeneration   int    `json:"expectedGeneration"`
	DataLossAcknowledged bool   `json:"dataLossAcknowledged,omitempty"`
	IdempotencyKey       string `json:"-"`
}

// ResizeFleetInput changes a fleet using a quote for the new total target.
// Removing workers requires DataLossAcknowledged.
type ResizeFleetInput struct {
	QuoteID              string `json:"quoteId"`
	ExpectedGeneration   int    `json:"expectedGeneration"`
	DataLossAcknowledged bool   `json:"dataLossAcknowledged,omitempty"`
	IdempotencyKey       string `json:"-"`
}

// GpuAllocation is a machine, fleet or machine cluster, including current
// progress, verified readiness and usage. Access is a separate read.
type GpuAllocation struct {
	GpuAllocationTerms
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Generation   int                  `json:"generation"`
	Status       string               `json:"status"`
	Phase        string               `json:"phase"`
	DesiredState string               `json:"desiredState"`
	CreatedAt    string               `json:"createdAt"`
	ReadyAt      *string              `json:"readyAt"`
	TerminatedAt *string              `json:"terminatedAt"`
	CheckedAt    *string              `json:"checkedAt"`
	Nodes        []GpuAllocationNode  `json:"nodes"`
	Progress     GpuProgress          `json:"progress"`
	Health       string               `json:"health"`
	Acceptance   *GpuAcceptance       `json:"acceptance"`
	Billing      GpuAllocationBilling `json:"billing"`
	Failure      *GpuOperationFailure `json:"failure"`
	NextActions  []string             `json:"nextActions"`
}

// GpuAllocationNode describes the current generation at a rank. StartupScript
// is the execution status, never the script itself.
type GpuAllocationNode struct {
	NodeID        string               `json:"nodeId"`
	Rank          int                  `json:"rank"`
	Generation    int                  `json:"generation"`
	Hostname      string               `json:"hostname"`
	Status        string               `json:"status"`
	Healthy       *bool                `json:"healthy"`
	NextActions   []string             `json:"nextActions"`
	StartupScript string               `json:"startupScript"`
	Failure       *GpuOperationFailure `json:"failure"`
}

type GpuProgress struct {
	TargetNodes    int `json:"targetNodes"`
	AllocatedNodes int `json:"allocatedNodes"`
	ReadyNodes     int `json:"readyNodes"`
}

// GpuAcceptance reports the verification performed for this allocation.
type GpuAcceptance struct {
	GPUCount             int      `json:"gpuCount"`
	PeerNetworkVerified  bool     `json:"peerNetworkVerified"`
	FabricVerified       bool     `json:"fabricVerified"`
	NCCLBusBandwidthGBps *float64 `json:"ncclBusBandwidthGBps"`
	CheckedAt            string   `json:"checkedAt"`
}

type GpuAllocationBilling struct {
	MeteredUsd    string  `json:"meteredUsd"`
	BilledSeconds float64 `json:"billedSeconds"`
	BillingImpact string  `json:"billingImpact"`
}

// GpuAllocationConnections contains current access information only when
// Available is true. Refresh it after a restart, resize or replacement.
type GpuAllocationConnections struct {
	Available bool            `json:"available"`
	Reason    *string         `json:"reason"`
	Next      *string         `json:"next"`
	Primary   *GpuNodeAccess  `json:"primary"`
	Nodes     []GpuNodeAccess `json:"nodes"`
}

type GpuNodeAccess struct {
	NodeID     string      `json:"nodeId"`
	Rank       int         `json:"rank"`
	Generation int         `json:"generation"`
	Hostname   string      `json:"hostname"`
	PrivateIP  *string     `json:"privateIp"`
	PublicIP   *string     `json:"publicIp"`
	SSH        *GpuNodeSSH `json:"ssh"`
}

type GpuNodeSSH struct {
	GpuSSH
	ProxyJump       string `json:"proxyJump,omitempty"`
	HostFingerprint string `json:"hostFingerprint,omitempty"`
}

// GpuInventory contains the requested inventory as text, even for JSON.
type GpuInventory struct {
	Format   string `json:"format"`
	Contents string `json:"contents"`
}

// GpuEvent is a lifecycle update, not a workload log line.
type GpuEvent struct {
	Cursor  string  `json:"cursor"`
	At      string  `json:"at"`
	Phase   string  `json:"phase"`
	Message string  `json:"message"`
	NodeID  *string `json:"nodeId"`
}

type GpuEvents struct {
	Data       []GpuEvent `json:"data"`
	NextCursor *string    `json:"nextCursor"`
}

// ResumeCursor returns the next page's cursor, or the cursor to poll from
// when caught up. Empty polls never reset the caller to the beginning.
func (p GpuEvents) ResumeCursor(previous string) string {
	if p.NextCursor != nil {
		return *p.NextCursor
	}
	if len(p.Data) != 0 {
		return p.Data[len(p.Data)-1].Cursor
	}
	return previous
}
