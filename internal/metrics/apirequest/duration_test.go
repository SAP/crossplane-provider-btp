package apirequest

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDurationWrapNilBase(t *testing.T) {
	rt := NewDurationRecorder().Wrap(nil, "test", func(*http.Request) string { return "" })
	transport, ok := rt.(*durationTransport)
	require.True(t, ok)
	require.Same(t, http.DefaultTransport, transport.base)
}
