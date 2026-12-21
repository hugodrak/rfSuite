package wmbus

import "fmt"

// Meter is the summary of one telegram, as exposed to the UI.
type Meter struct {
	Manufacturer     string  `json:"manufacturer"`
	ManufacturerName string  `json:"manufacturer_name,omitempty"`
	ID               string  `json:"id"`
	Version          int     `json:"version"`
	Type             int     `json:"type"`
	TypeText         string  `json:"type_text"`
	Medium           string  `json:"medium"`
	CI               string  `json:"ci"`
	Header           string  `json:"header,omitempty"`
	Access           int     `json:"access"`
	Status           string  `json:"status,omitempty"`
	Mode             int     `json:"mode"`
	ModeText         string  `json:"mode_text,omitempty"`
	Encrypted        bool    `json:"encrypted"`
	Decrypted        bool    `json:"decrypted"`
	Values           []Value `json:"values"`
	Error            string  `json:"error,omitempty"`
}

// Decode summarises a frame. Payload content is only touched when
// payload is true (the meter belongs to the user) and, for encrypted
// telegrams, only with the user's key for this meter ID. Without both,
// only header fields are returned.
func Decode(f *Frame, key []byte, payload bool) Meter {
	m := Meter{
		Manufacturer: f.Manufacturer, ManufacturerName: ManufacturerName(f.Manufacturer),
		ID: f.ID, Version: int(f.Version), Type: int(f.Type), TypeText: f.TypeText, Medium: Medium(f.Type),
		CI: fmt.Sprintf("0x%02X", f.CI), Mode: -1, Values: []Value{},
	}
	t, err := ParseTransport(f)
	if t != nil {
		m.Header, m.Access, m.Mode, m.ModeText, m.Encrypted = t.Header, int(t.Access), t.Mode, t.ModeText, t.Encrypted
		if t.Header == "short" || t.Header == "long" {
			m.Status = StatusText(t.Status)
		}
		if t.LongID != "" { // meter behind a converter/repeater
			m.ID, m.Manufacturer = t.LongID, t.LongManufacturer
			m.ManufacturerName = ManufacturerName(t.LongManufacturer)
			m.Version, m.Type, m.TypeText, m.Medium = int(t.LongVersion), int(t.LongType), DeviceType(t.LongType), Medium(t.LongType)
		}
	}
	if err != nil {
		m.Error = err.Error()
		return m
	}
	if !payload || t.Header == "mfct" || t.Header == "unknown" || t.Header == "ell-enc" {
		return m
	}
	if t.Encrypted && len(key) == 0 {
		return m
	}
	body, err := t.Decrypt(key)
	if err != nil {
		m.Error = err.Error()
		return m
	}
	m.Decrypted = t.Encrypted
	vals, err := DecodeRecords(body)
	m.Values = append(m.Values, vals...)
	if err != nil {
		m.Error = err.Error()
	}
	return m
}
