package interop

import "encoding/json"

// A Provenance is what the transcripts were produced against. Without it "the two
// SDKs agree" is an anecdote rather than release evidence.
type Provenance struct {
	Commit  string `json:"sdkCommit"`
	Version string `json:"sdkVersion"`
	Schema  string `json:"schemaRelease"`
}

// A Transcript is one scenario's wire log, plus what the client observed while it
// happened.
//
// The observations are the point of recording anything: the messages prove the
// two implementations exchanged what they exchanged, and these prove this package
// made the right thing of them.
type Transcript struct {
	Comment    string     `json:"$comment"`
	Scenario   string     `json:"scenario"`
	Provenance Provenance `json:"provenance"`
	Observed   Observed   `json:"observed"`
	Messages   []Recorded `json:"messages"`
}

// A Recorded is one message, and which side sent it.
type Recorded struct {
	From    string          `json:"from"`
	Message json.RawMessage `json:"message"`
}

// Observed is what the client's handlers saw.
type Observed struct {
	Updates            []string `json:"updates"`
	PermissionRequests int      `json:"permissionRequests"`
	StopReason         string   `json:"stopReason"`
	FilesRead          []string `json:"filesRead"`
	FilesWritten       []string `json:"filesWritten"`
	TerminalsCreated   int      `json:"terminalsCreated"`
	Elicitations       []string `json:"elicitations,omitempty"`
	ElicitationsDone   []string `json:"elicitationsDone,omitempty"`
	AuthRequired       bool     `json:"authRequired"`
	Authenticated      bool     `json:"authenticated"`
}
