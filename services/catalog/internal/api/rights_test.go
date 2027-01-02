package api_test

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

type rights struct{ Licence, Name, URL, Source, Credit string }

func rightsOf(t *testing.T, mux *http.ServeMux, track string) *rights {
	t.Helper()
	return read[struct{ Rights *rights }](t, get(t, mux, "/tracks/"+track), http.StatusOK).Rights
}

func TestATrackSaysOnWhatTermsItIsHere(t *testing.T) {
	mux, _ := newServer(t)
	user := uuid.NewString()
	const page = "https://example.org/registan?a=1&b=2"
	sent := send(t, mux, user, "title=Registan&artist=Nazira&licence=CC-BY-SA-3.0&credit=Nazira+%26+friends&source="+url.QueryEscape(page), true)
	want := rights{"CC-BY-SA-3.0", "CC BY-SA 3.0", "https://creativecommons.org/licenses/by-sa/3.0/", page, "Nazira & friends"}
	if got := rightsOf(t, mux, *sent.TrackID); got == nil || *got != want {
		t.Errorf("the track says %+v", got)
	}
	// Whoever finds it in a list may never open anything else.
	items := read[struct{ Items []struct{ Rights *rights } }](t, get(t, mux, "/tracks"), http.StatusOK).Items
	if len(items) != 1 || items[0].Rights == nil || *items[0].Rights != want {
		t.Errorf("the list says %+v", items)
	}

	// Their own after all: nothing of the other maker may be left with it.
	path := "/uploads/" + sent.ID
	changed := read[struct{ Rights *rights }](t,
		as(t, mux, user, http.MethodPatch, path, `{"rights":{"licence":"all-rights-reserved"}}`), http.StatusOK).Rights
	own := rights{Licence: "all-rights-reserved", Name: "All rights reserved"}
	if changed == nil || *changed != own {
		t.Errorf("its uploader is told %+v", changed)
	}
	if got := rightsOf(t, mux, *sent.TrackID); got == nil || *got != own {
		t.Errorf("the track now says %+v", got)
	}
	read[mine](t, as(t, mux, user, http.MethodPatch, path, `{"title":"Registon"}`), http.StatusOK)
	if got := rightsOf(t, mux, *sent.TrackID); got == nil || *got != own {
		t.Errorf("a new title made it %+v", got)
	}
}

func TestEveryLicenceCanBeKept(t *testing.T) {
	// What there is to choose is in the code, and what may be stored in a check.
	contract, err := os.ReadFile("../../../../packages/contracts/openapi/bff.yaml")
	if err != nil {
		t.Fatal(err)
	}
	mux, _ := newServer(t)
	for id := range store.Licences {
		if !strings.Contains(string(contract), "        - "+id+"\n") {
			t.Errorf("the contract does not know of %s", id)
		}
		sent := send(t, mux, uuid.NewString(), "title=T&artist=A&album=B&position=1&licence="+id, false)
		if sent.ID == "" {
			t.Errorf("%s was not taken", id)
		}
	}
	if len(store.Licences) != 14 {
		t.Errorf("there are %d", len(store.Licences))
	}
}

func TestTermsThatCannotBeAreRefused(t *testing.T) {
	mux, _ := newServer(t)
	user := uuid.NewString()
	sent := send(t, mux, user, "title=Qurultoy&artist=Nazira&licence=CC0-1.0", true)
	for what, said := range map[string]url.Values{
		"none":                        {},
		"one nobody has heard of":     {"licence": {"WTFPL"}},
		"a script for a source":       {"licence": {"CC-BY-4.0"}, "source": {"javascript:alert(1)"}},
		"a script with a host":        {"licence": {"CC-BY-4.0"}, "source": {"javascript://example.org/%0Aalert(1)"}},
		"no page":                     {"licence": {"CC-BY-4.0"}, "source": {"https://"}},
		"words for a source":          {"licence": {"CC-BY-4.0"}, "source": {"a friend"}},
		"a source with a password":    {"licence": {"CC-BY-4.0"}, "source": {"https://jamendo.com@example.org/"}},
		"a source without end":        {"licence": {"CC-BY-4.0"}, "source": {"https://a.b/" + strings.Repeat("c", 2000)}},
		"another's, all reserved":     {"licence": {store.AllRightsReserved}, "source": {"https://example.org/"}},
		"a credit for their own":      {"licence": {"CC-BY-4.0"}, "credit": {"Bobur"}},
		"a credit with a line in it":  {"licence": {"CC-BY-4.0"}, "source": {"https://a.b/"}, "credit": {"a\nb"}},
		"a credit longer than a page": {"licence": {"CC-BY-4.0"}, "source": {"https://a.b/"}, "credit": {strings.Repeat("ж", 301)}},
	} {
		for _, how := range []string{"", "&size=10"} {
			if code := as(t, mux, user, http.MethodPost, "/uploads?title=T&artist=A"+how+"&"+said.Encode(), "x").Code; code != http.StatusUnprocessableEntity {
				t.Errorf("%s (%q): got %d", what, how, code)
			}
		}
		body := `{"rights":{"licence":"` + said.Get("licence") + `","source":"` + said.Get("source") +
			`","credit":"` + strings.ReplaceAll(said.Get("credit"), "\n", `\n`) + `"}}`
		if code := as(t, mux, user, http.MethodPatch, "/uploads/"+sent.ID, body).Code; code != http.StatusUnprocessableEntity {
			t.Errorf("%s, afterwards: got %d", what, code)
		}
	}
	if got := rightsOf(t, mux, *sent.TrackID); got == nil || got.Licence != "CC0-1.0" {
		t.Errorf("it is left with %+v", got)
	}
}

func TestWhatWasHereBeforeItWasAskedIsStillHeardAndHidden(t *testing.T) {
	mux, _ := newServer(t)
	user := uuid.NewString()
	sent := send(t, mux, user, "title=Qurultoy&artist=Nazira&licence=CC0-1.0", true)
	sql(t, `update catalog.tracks set licence = null where id = $1`, *sent.TrackID)
	if got := rightsOf(t, mux, *sent.TrackID); got != nil {
		t.Errorf("it claims %+v", got)
	}
	read[mine](t, as(t, mux, user, http.MethodPatch, "/uploads/"+sent.ID, `{"title":"Q"}`), http.StatusOK)
	if u := read[mine](t, as(t, mux, user, http.MethodPatch, "/uploads/"+sent.ID, `{"withdrawn":true}`), http.StatusOK); !u.Withdrawn {
		t.Error("it cannot be hidden")
	}
}
