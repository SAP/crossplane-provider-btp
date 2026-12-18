package pollinterval

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func TestRecorder(t *testing.T) {
	reg := prometheus.NewRegistry()
	recorder, err := NewRecorder(reg)
	require.NoError(t, err)

	duplicate, err := NewRecorder(reg)
	require.Nil(t, duplicate)
	var alreadyRegistered prometheus.AlreadyRegisteredError
	require.ErrorAs(t, err, &alreadyRegistered)

	families, err := reg.Gather()
	require.NoError(t, err)
	require.Empty(t, families, "series should be absent until first observed")

	recorder.Observe("Subaccount", "annotation", 1250*time.Millisecond)
	families, err = reg.Gather()
	require.NoError(t, err)
	require.Len(t, families, 1)
	require.Equal(t, metricName, families[0].GetName())
	require.Len(t, families[0].GetMetric(), 1)
	histogram := families[0].GetMetric()[0].GetHistogram()
	require.NotNil(t, histogram)
	require.EqualValues(t, 1, histogram.GetSampleCount())
	require.Equal(t, 1.25, histogram.GetSampleSum())
}
