package model

const SchemaVersion = 1

const (
	StatusHealthy    = "healthy"
	StatusCorrupt    = "corrupt"
	StatusIncomplete = "incomplete"
)

const (
	KindSegmentHeader    = "segment_header"
	KindSegmentDirectory = "segment_directory"
	KindSegmentFooter    = "segment_footer"
	KindGroupHeader      = "group_header"
	KindGroupData        = "group_data"
	KindUnattributed     = "unattributed"
)

type ByteRange struct {
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

type Group struct {
	GroupID       uint64   `json:"group_id"`
	TxnID         uint64   `json:"txn_id"`
	SegmentID     uint64   `json:"segment_id"`
	Offset        int64    `json:"offset"`
	Length        int64    `json:"length"`
	PayloadOffset int64    `json:"payload_offset"`
	PayloadLength int64    `json:"payload_length"`
	FirstLSN      uint64   `json:"first_lsn"`
	RecordCount   uint32   `json:"record_count"`
	Flags         uint32   `json:"flags"`
	Status        string   `json:"status"`
	Reasons       []string `json:"reasons,omitempty"`
}

type Segment struct {
	SegmentID       uint64      `json:"segment_id"`
	File            string      `json:"file"`
	Size            int64       `json:"size"`
	Status          string      `json:"status"`
	BaseLSN         uint64      `json:"base_lsn"`
	HeaderValid     bool        `json:"header_valid"`
	DirectoryValid  bool        `json:"directory_valid"`
	FooterValid     bool        `json:"footer_valid"`
	Groups          []Group     `json:"groups"`
	CorruptRanges   []ByteRange `json:"corrupt_ranges,omitempty"`
	CoveredBytes    int64       `json:"covered_bytes"`
	Unattributed    int64       `json:"unattributed_bytes"`
	GroupCount      int         `json:"group_count"`
	HealthyGroups   int         `json:"healthy_groups"`
	CorruptGroups   int         `json:"corrupt_groups"`
	DirectoryOffset int64       `json:"directory_offset"`
	DirectoryLength int64       `json:"directory_length"`
}

type Transaction struct {
	TxnID          uint64   `json:"txn_id"`
	Status         string   `json:"status"`
	Recoverable    bool     `json:"recoverable"`
	Groups         []uint64 `json:"groups"`
	CorruptGroups  []uint64 `json:"corrupt_groups,omitempty"`
	Reasons        []string `json:"reasons,omitempty"`
	FirstSegmentID uint64   `json:"first_segment_id"`
	LastSegmentID  uint64   `json:"last_segment_id"`
	Bytes          int64    `json:"bytes"`
}

type Summary struct {
	SegmentCount        int   `json:"segment_count"`
	HealthySegments     int   `json:"healthy_segments"`
	CorruptSegments     int   `json:"corrupt_segments"`
	GroupCount          int   `json:"group_count"`
	HealthyGroups       int   `json:"healthy_groups"`
	CorruptGroups       int   `json:"corrupt_groups"`
	TransactionCount    int   `json:"transaction_count"`
	HealthyTransactions int   `json:"healthy_transactions"`
	CorruptTransactions int   `json:"corrupt_transactions"`
	UnknownGroups       int   `json:"unknown_groups"`
	TotalBytes          int64 `json:"total_bytes"`
	CoveredBytes        int64 `json:"covered_bytes"`
	UnattributedBytes   int64 `json:"unattributed_bytes"`
	Exact               bool  `json:"exact"`
}

type Report struct {
	SchemaVersion  int           `json:"schema_version"`
	WALDir         string        `json:"wal_dir"`
	GeneratedAt    string        `json:"generated_at"`
	DurationMillis float64       `json:"duration_ms"`
	Segments       []Segment     `json:"segments"`
	Transactions   []Transaction `json:"transactions"`
	Summary        Summary       `json:"summary"`
}
