package main

import (
	"context"
	"encoding/json"
	"log"
	"time"
)

// Trunk registrations are done by kamailio's uac module, which has no event
// for a successful registration. regSync polls uac.reg_dump and writes the
// times of a valid registration to trunks.reg_last and trunks.reg_expires.

const (
	regSyncInterval = 10 * time.Second
	uacRegOnline    = 1 << 2 // UAC_REG_ONLINE in kamailio's uac_reg.c
)

// uacReg is one record of uac.reg_dump. After a successful REGISTER,
// timer_expires is the send time plus the expires granted by the provider.
type uacReg struct {
	LUUID        string `json:"l_uuid"`   // auth_username of the trunk (view uacreg)
	RDomain      string `json:"r_domain"` // domain of the trunk
	Flags        int    `json:"flags"`
	TimerExpires int64  `json:"timer_expires"`
}

// onlineRegs returns the records of uac.reg_dump with a valid registration
func onlineRegs(raw json.RawMessage) ([]uacReg, error) {
	var all []uacReg
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	var out []uacReg
	for _, r := range all {
		if r.Flags&uacRegOnline != 0 && r.TimerExpires > 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

// syncTrunkRegs writes new registration times. A record whose expiry changed
// was registered again since the last poll: reg_last is the time of the poll.
func (d *DB) syncTrunkRegs(ctx context.Context, regs []uacReg, now time.Time) (int, error) {
	n := 0
	for _, r := range regs {
		tag, err := d.pool.Exec(ctx, `
			UPDATE trunks SET reg_last = $3, reg_expires = $4
			WHERE register AND auth_username = $1 AND domain = $2
			  AND reg_expires IS DISTINCT FROM $4`,
			r.LUUID, r.RDomain, now.Unix(), r.TimerExpires)
		if err != nil {
			return n, err
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

// regSync runs forever, errors are logged once until the next success
func (s *server) regSync() {
	var lastErr string
	report := func(err error) {
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != lastErr {
			if msg != "" {
				log.Printf("trunk registration times: %v", err)
			} else if lastErr != "" {
				log.Print("trunk registration times: ok again")
			}
			lastErr = msg
		}
	}
	for {
		time.Sleep(regSyncInterval)
		if !s.ready.Load() {
			continue
		}
		raw, err := s.kam.rpc("uac.reg_dump", nil)
		if err != nil {
			report(err)
			continue
		}
		regs, err := onlineRegs(raw)
		if err != nil {
			report(err)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err = s.db.syncTrunkRegs(ctx, regs, time.Now())
		cancel()
		report(err)
	}
}
