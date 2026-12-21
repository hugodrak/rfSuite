package ais

var navStatusText = [16]string{
	"Under way using engine", "At anchor", "Not under command", "Restricted manoeuvrability",
	"Constrained by draught", "Moored", "Aground", "Engaged in fishing",
	"Under way sailing", "Reserved (HSC)", "Reserved (WIG)", "Power-driven vessel towing astern",
	"Power-driven vessel pushing ahead", "Reserved", "AIS-SART / MOB / EPIRB active", "Not defined",
}

// NavStatusText returns the navigational status description.
func NavStatusText(v int) string {
	if v < 0 || v > 15 {
		return ""
	}
	return navStatusText[v]
}

// ShipTypeText returns the ITU-R M.1371 ship and cargo type description.
func ShipTypeText(t int) string {
	switch {
	case t == 0:
		return "Not available"
	case t >= 1 && t <= 19:
		return "Reserved"
	case t >= 20 && t <= 29:
		return "Wing in ground" + hazSuffix(t-20)
	case t == 30:
		return "Fishing"
	case t == 31:
		return "Towing"
	case t == 32:
		return "Towing (large)"
	case t == 33:
		return "Dredging / underwater ops"
	case t == 34:
		return "Diving ops"
	case t == 35:
		return "Military ops"
	case t == 36:
		return "Sailing"
	case t == 37:
		return "Pleasure craft"
	case t == 38 || t == 39:
		return "Reserved"
	case t >= 40 && t <= 49:
		return "High-speed craft" + hazSuffix(t-40)
	case t == 50:
		return "Pilot vessel"
	case t == 51:
		return "Search and rescue vessel"
	case t == 52:
		return "Tug"
	case t == 53:
		return "Port tender"
	case t == 54:
		return "Anti-pollution equipment"
	case t == 55:
		return "Law enforcement"
	case t == 56 || t == 57:
		return "Local vessel"
	case t == 58:
		return "Medical transport"
	case t == 59:
		return "Noncombatant ship (RR Res. 18)"
	case t >= 60 && t <= 69:
		return "Passenger" + hazSuffix(t-60)
	case t >= 70 && t <= 79:
		return "Cargo" + hazSuffix(t-70)
	case t >= 80 && t <= 89:
		return "Tanker" + hazSuffix(t-80)
	case t >= 90 && t <= 99:
		return "Other" + hazSuffix(t-90)
	}
	return ""
}

func hazSuffix(d int) string {
	switch d {
	case 1:
		return ", hazardous cat. A"
	case 2:
		return ", hazardous cat. B"
	case 3:
		return ", hazardous cat. C"
	case 4:
		return ", hazardous cat. D"
	}
	return ""
}

var aidTypeText = [32]string{
	"Not specified", "Reference point", "RACON", "Fixed structure off shore",
	"Spare", "Light, without sectors", "Light, with sectors", "Leading light front",
	"Leading light rear", "Beacon, cardinal N", "Beacon, cardinal E", "Beacon, cardinal S",
	"Beacon, cardinal W", "Beacon, port hand", "Beacon, starboard hand", "Beacon, preferred channel port",
	"Beacon, preferred channel starboard", "Beacon, isolated danger", "Beacon, safe water", "Beacon, special mark",
	"Cardinal mark N", "Cardinal mark E", "Cardinal mark S", "Cardinal mark W",
	"Port hand mark", "Starboard hand mark", "Preferred channel port", "Preferred channel starboard",
	"Isolated danger", "Safe water", "Special mark", "Light vessel / LANBY / rig",
}

// AidTypeText returns the aid-to-navigation type description (type 21).
func AidTypeText(v int) string {
	if v < 0 || v > 31 {
		return ""
	}
	return aidTypeText[v]
}
