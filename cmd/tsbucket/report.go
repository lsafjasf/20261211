package main

// Report mirrors the tsbucket-acceptance/v1 JSON schema field-for-field.
type Report struct {
	Schema      string         `json:"schema"`
	GeneratedAt string         `json:"generated_at"`
	GoVersion   string         `json:"go_version"`
	Platform    string         `json:"platform"`
	Config      ReportConfig   `json:"config"`
	Legal       LegalReport    `json:"legal"`
	Illegal     IllegalReport  `json:"illegal"`
	Recovery    RecoveryReport `json:"recovery"`
	Memory      MemoryReport   `json:"memory"`
	Pass        bool           `json:"pass"`
}

type ReportConfig struct {
	LegalSequences    int    `json:"legal_sequences"`
	MaxSequenceLength int    `json:"max_sequence_length"`
	LargeBlockValues  int    `json:"large_block_values"`
	ReportPath        string `json:"report_path"`
}

type LegalReport struct {
	Sequences              int     `json:"sequences"`
	Values                 int     `json:"values"`
	MatchedValues          int     `json:"matched_values"`
	ValueConsistencyRate   float64 `json:"value_consistency_rate"`
	EncodedBytes           int     `json:"encoded_bytes"`
	RawBytes               int     `json:"raw_bytes"`
	CompressedToRawRatio   float64 `json:"compressed_to_raw_ratio"`
	CrossBucketTransitions int     `json:"cross_bucket_transitions"`
	NegativeDeltas         int     `json:"negative_deltas"`
}

type IllegalReport struct {
	Blocks          int            `json:"blocks"`
	Rejected        int            `json:"rejected"`
	RecognitionRate float64        `json:"recognition_rate"`
	Categories      map[string]int `json:"categories"`
}

type RecoveryReport struct {
	Values   int       `json:"values"`
	RunMS    []float64 `json:"run_ms"`
	MedianMS float64   `json:"median_ms"`
	WorstMS  float64   `json:"worst_ms"`
	LimitMS  float64   `json:"limit_ms"`
	Pass     bool      `json:"pass"`
}

type MemoryReport struct {
	PeakRSSBytes          int64   `json:"peak_rss_bytes"`
	PeakRSSMiB            float64 `json:"peak_rss_mib"`
	DecodedValuesBytes    int64   `json:"decoded_values_bytes"`
	DecoderHeapDeltaBytes int64   `json:"decoder_heap_delta_bytes"`
	AdditionalBudgetBytes int64   `json:"additional_budget_bytes"`
	HardLimitBytes        int64   `json:"hard_limit_bytes"`
	Pass                  bool    `json:"pass"`
}
