package rooms

import "testing"

func TestHowLongARoomIsHeard(t *testing.T) {
	type beat struct {
		atS     int64
		state   State
		playing bool
	}
	one := State{TrackID: "one", LoadedAtMs: 1_000_000}
	again := State{TrackID: "one", LoadedAtMs: 1_050_000}
	for what, c := range map[string]struct {
		beats []beat
		want  int
	}{
		"half a minute":                             {[]beat{{1000, one, true}, {1015, one, true}, {1030, one, true}, {1045, one, true}}, 1},
		"not quite":                                 {[]beat{{1000, one, true}, {1015, one, true}, {1029, one, true}}, 0},
		"arriving is not listening":                 {[]beat{{1040, one, true}, {1055, one, true}}, 0},
		"in the room and silent":                    {[]beat{{1000, one, false}, {1015, one, false}, {1030, one, false}, {1045, one, true}}, 0},
		"no word for a minute":                      {[]beat{{1000, one, true}, {1060, one, true}, {1075, one, true}}, 0},
		"put on again":                              {[]beat{{1000, one, true}, {1015, one, true}, {1030, one, true}, {1050, again, true}, {1065, again, true}, {1080, again, true}}, 2},
		"the one before it was heard, and not this": {[]beat{{1036, one, true}, {1051, again, true}, {1066, again, true}, {1079, again, true}}, 0},
		"nothing on":                                {[]beat{{1000, State{}, true}, {1020, State{}, true}, {1040, State{}, true}}, 0},
	} {
		var l Listen
		got := 0
		for _, b := range c.beats {
			if l.Heard(b.state, b.playing, b.atS*1000) {
				got++
				l.Noted()
			}
		}
		if got != c.want {
			t.Errorf("%s: %d plays, want %d", what, got, c.want)
		}
	}

	var l Listen
	l.Heard(one, true, 1_000_000)
	l.Heard(one, true, 1_020_000)
	if !l.Heard(one, true, 1_040_000) || !l.Heard(one, true, 1_041_000) {
		t.Error("one that could not be noted is forgotten")
	}
}
