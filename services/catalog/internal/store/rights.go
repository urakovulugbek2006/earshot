package store

import (
	"fmt"
	"strings"
)

// Rights are on what terms a track is here.
type Rights struct {
	// One of Licences, by its SPDX name.
	Licence string
	// Where it was taken from. Nil is the uploader's own.
	Source *string
	// How its maker asks to be named, if not by the artist's name.
	Credit *string
}

// AllRightsReserved is for a maker who lets it be played here and nothing more.
// Nobody else can say it: that somebody else allowed it is not something we can
// see.
const AllRightsReserved = "all-rights-reserved"

// Licence is what a listener is shown of one, and where its text is.
type Licence struct{ Name, URL string }

// Licences are those a track can have. The last two versions of Creative Commons,
// since a track has the one its maker chose, and a good part of what there is to
// take was there before 2013.
var Licences = func() map[string]Licence {
	all := map[string]Licence{
		AllRightsReserved: {Name: "All rights reserved"},
		"CC0-1.0":         {"CC0", "https://creativecommons.org/publicdomain/zero/1.0/"},
	}
	for _, kind := range []string{"BY", "BY-SA", "BY-ND", "BY-NC", "BY-NC-SA", "BY-NC-ND"} {
		for _, version := range []string{"4.0", "3.0"} {
			all["CC-"+kind+"-"+version] = Licence{
				Name: "CC " + kind + " " + version,
				URL:  fmt.Sprintf("https://creativecommons.org/licenses/%s/%s/", strings.ToLower(kind), version),
			}
		}
	}
	return all
}()

// rightsOf puts the columns back together. Nil for what came before it was asked.
func rightsOf(licence, source, credit *string) *Rights {
	if licence == nil {
		return nil
	}
	return &Rights{Licence: *licence, Source: source, Credit: credit}
}
