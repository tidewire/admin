package main

import "testing"

func TestOnlineRegs(t *testing.T) {
	raw := []byte(`[
		{"l_uuid": "4930111111", "r_domain": "sip.provider-a.example", "flags": 20, "timer_expires": 1797760000, "expires": 300},
		{"l_uuid": "acct42", "r_domain": "sip.provider-b.example", "flags": 18, "timer_expires": 1797759000},
		{"l_uuid": "x", "r_domain": "y", "flags": 1, "timer_expires": 0}
	]`)
	regs, err := onlineRegs(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(regs) != 1 || regs[0].LUUID != "4930111111" || regs[0].TimerExpires != 1797760000 {
		t.Fatalf("got %+v", regs)
	}
	for _, empty := range []string{"", "null", "[]"} {
		if regs, err := onlineRegs([]byte(empty)); err != nil || len(regs) != 0 {
			t.Errorf("%q: %v %v", empty, regs, err)
		}
	}
}
