package types

// GpuSelection is shared by offer searches, quotes and failure alternatives.
// MaxHourlyPrice caps the whole order. Zero-valued optional sizes are omitted.
type GpuSelection struct {
	Environment       string               `json:"environment"`
	Deployment        string               `json:"deployment"`
	PurchasingModel   string               `json:"purchasingModel"`
	Nodes             int                  `json:"nodes"`
	GpusPerNode       int                  `json:"gpusPerNode"`
	Accelerator       string               `json:"accelerator,omitempty"`
	AcceleratorFamily string               `json:"acceleratorFamily,omitempty"`
	MinMemoryGb       int                  `json:"minMemoryGb,omitempty"`
	MinVCPUs          int                  `json:"minVcpus,omitempty"`
	MinRAMGiB         int                  `json:"minRamGiB,omitempty"`
	MinBootDiskGiB    int                  `json:"minBootDiskGiB,omitempty"`
	MinLocalNVMeGiB   int                  `json:"minLocalNvmeGiB,omitempty"`
	PublicIP          string               `json:"publicIp,omitempty"`
	Region            string               `json:"region,omitempty"`
	Interconnect      string               `json:"interconnect,omitempty"`
	OSProfile         string               `json:"osProfile,omitempty"`
	Image             string               `json:"image,omitempty"`
	DiskGb            int                  `json:"diskGb,omitempty"`
	Storage           *GpuSelectionStorage `json:"storage,omitempty"`
	MaxHourlyPrice    string               `json:"maxHourlyPrice,omitempty"`
	MinReadyNodes     int                  `json:"minReadyNodes,omitempty"`
	MaintainTarget    *bool                `json:"maintainTarget,omitempty"`
}

// GpuSelectionStorage uses exactly one of SizeGiB, MinGiB and VolumeID.
type GpuSelectionStorage struct {
	Class    string `json:"class"`
	SizeGiB  int    `json:"sizeGiB,omitempty"`
	MinGiB   int    `json:"minGiB,omitempty"`
	VolumeID string `json:"volumeId,omitempty"`
	Growable *bool  `json:"growable,omitempty"`
}
