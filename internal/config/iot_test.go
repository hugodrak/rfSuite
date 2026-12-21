package config

import "testing"

func TestIoTMeterKeyRedaction(t *testing.T) {
	stored := Default()
	stored.IoT.MeterKeys = []IoTMeterKey{{ID: "11111111", Key: "AA", Label: "a"}, {ID: "22222222", Key: "BB", Label: "b"}}
	red := Redacted(stored)
	for _, k := range red.IoT.MeterKeys {
		if k.Key != RedactedToken {
			t.Fatalf("not redacted: %+v", k)
		}
	}
	if stored.IoT.MeterKeys[0].Key != "AA" {
		t.Fatal("Redacted modified the stored config")
	}
	// the UI drops the first row and sends the second back masked: the key
	// must follow its meter ID, not its position
	next := Default()
	next.IoT.MeterKeys = []IoTMeterKey{{ID: "22222222", Key: RedactedToken}, {ID: "333", Key: RedactedToken}, {ID: "4", Key: "CC"}}
	RestoreSecrets(stored, &next)
	if got := next.IoT.MeterKeys; got[0].Key != "BB" || got[1].Key != "" || got[2].Key != "CC" {
		t.Fatalf("restore: %+v", got)
	}
}
