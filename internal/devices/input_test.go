package devices

import (
	"testing"
	"time"

	"mimac.local/mimac/internal/bridge"
)

func TestEdgeRetainsTimestampAndCancellationKind(t *testing.T) {
	device, err := bridge.NewDevice("test", 1)
	if err != nil {
		t.Fatal(err)
	}
	press, err := bridge.NewPressToken(device, "voice", 1)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(123, 456)
	edge := Edge{Kind: EdgeCancel, Press: press, At: at}
	if edge.Kind != EdgeCancel || edge.Press != press || !edge.At.Equal(at) {
		t.Fatalf("cancel edge lost its event identity or timestamp: %+v", edge)
	}
}
