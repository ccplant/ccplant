package bridge

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRewindJournalRejectsUnverifiedOutcome(t *testing.T) {
	const pending = `{"jsonrpc":"2.0","method":"_ccplant/rewind_pending","params":{"sessionId":"root","cursorId":"cursor","checkpointId":"checkpoint","confirmed":true}}`
	tests := []struct {
		name    string
		result  string
		wantErr string
	}{
		{
			name:    "missing result",
			wantErr: "rewind with an unknown outcome",
		},
		{
			name:    "different checkpoint",
			result:  `{"jsonrpc":"2.0","method":"_ccplant/rewind_result","params":{"sessionId":"root","cursorId":"cursor","checkpointId":"different","start":0,"result":{"rewound":true}}}`,
			wantErr: "rewind without a verified workspace checkpoint",
		},
		{
			name:    "different provider session",
			result:  `{"jsonrpc":"2.0","method":"_ccplant/rewind_result","params":{"sessionId":"other","cursorId":"cursor","checkpointId":"checkpoint","start":0,"result":{"rewound":true}}}`,
			wantErr: "rewind journal belongs to a different provider session",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "history.jsonl")
			journal := []byte(pending + "\n" + tt.result + "\n")
			require.NoError(t, os.WriteFile(path, journal, 0600))

			b := New(nil, "root", false, "", false)
			require.ErrorContains(t, b.SetHistoryFile(path), tt.wantErr)

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, journal, data)
		})
	}
}

func TestRewindJournalReopensAfterRecordedRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	journal := []byte(`{"jsonrpc":"2.0","method":"_ccplant/rewind_pending","params":{"sessionId":"root","cursorId":"cursor","checkpointId":"checkpoint","confirmed":true}}
{"jsonrpc":"2.0","method":"_ccplant/rewind_result","params":{"sessionId":"root","cursorId":"cursor","checkpointId":"checkpoint","confirmed":true,"result":{"rewound":false,"reason":"backgroundWork"}}}
`)
	require.NoError(t, os.WriteFile(path, journal, 0600))

	b := New(nil, "root", false, "", false)
	require.NoError(t, b.SetHistoryFile(path))
	require.Empty(t, b.lastSuccessfulRewind)
	require.NotNil(t, b.rewindResult)
	require.Equal(t, "backgroundWork", b.rewindResult.Result.Reason)
}
