package api

import "testing"

// A setting whose value would be ignored is refused when it is changed, and a value stored by an
// older version does not block changing another one.
func TestMergeSettingsRefusesValuesWithoutEffect(t *testing.T) {
	for patch, ok := range map[string]bool{
		`{"expiry_seconds":{"upi":600}}`:         true,
		`{"expiry_seconds":{"upi":30}}`:          false,
		`{"expiry_seconds":{"upi":2592001}}`:     false,
		`{"expiry_seconds":{"uip":600}}`:         false,
		`{"expiry_grace_seconds":{"card":0}}`:    true,
		`{"expiry_grace_seconds":{"card":9e5}}`:  false,
		`{"review_window_hours":72}`:             true,
		`{"review_window_hours":721}`:            false,
		`{"refund_approval_threshold":-1}`:       false,
		`{"allowed_currencies":["INR","USD"]}`:   true,
		`{"allowed_currencies":["INR","rupee"]}`: false,
		`{"request_log_bodies":false}`:           true,
		`{"request_log_bodies":true}`:            false,
		`{"no_such_setting":1}`:                  false,
	} {
		if _, _, err := mergeSettings(nil, []byte(patch)); (err == nil) != ok {
			t.Errorf("%s: %v, want accepted=%v", patch, err, ok)
		}
	}
	stored := []byte(`{"request_log_bodies":true,"review_window_hours":9999}`)
	if _, changed, err := mergeSettings(stored, []byte(`{"request_log_bodies":true,"allowed_currencies":["INR"]}`)); err != nil || len(changed) != 1 {
		t.Errorf("another setting cannot be changed: %v %v", changed, err)
	}
}
