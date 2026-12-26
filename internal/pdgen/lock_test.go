package pdgen_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/lesomnus/payday/internal/pdgen"
)

// locked is a lock of two messages: a correction of two kinds, and a move of
// one.
func locked() *pdgen.Lock {
	return &pdgen.Lock{
		Kinds: map[string]string{
			"correct":    "app.Corrected",
			"retract":    "app.Corrected",
			"robot.move": "app.RobotMoved",
		},
		Messages: map[string]pdgen.LockMessage{
			"app.Corrected":  {1: {JSON: "event", Kind: "bytes"}, 2: {JSON: "at", Kind: "message", Type: "google.protobuf.Timestamp"}},
			"app.RobotMoved": {1: {JSON: "robot", Kind: "bytes"}},
		},
	}
}

// TestALockKeepsEveryKindWithItsMessage: a kind no message declares now --
// dropped by its message, or its message gone -- and a kind another message
// declares now are refused, a line for each kind; a kind a message takes is
// added. The message is the lock's once however many kinds hold it, and its
// going is said by its kinds.
func TestALockKeepsEveryKindWithItsMessage(t *testing.T) {
	t.Run("a kind a message takes", func(t *testing.T) {
		x := require.New(t)

		next := locked()
		next.Kinds["undo"] = "app.Corrected"

		v, err := locked().Admit(next)
		x.NoError(err)
		x.Equal(map[string]string{
			"correct":    "app.Corrected",
			"retract":    "app.Corrected",
			"robot.move": "app.RobotMoved",
			"undo":       "app.Corrected",
		}, v.Kinds)
		x.Len(v.Messages, 2)
	})

	for name, tc := range map[string]struct {
		edit func(*pdgen.Lock)
		want []string
	}{
		"a kind its message dropped": {
			func(l *pdgen.Lock) { delete(l.Kinds, "retract") },
			[]string{`kind "retract": its rows hold app.Corrected, and no message declares it now`},
		},
		"a kind moved to another message": {
			func(l *pdgen.Lock) { l.Kinds["retract"] = "app.RobotMoved" },
			[]string{`kind "retract": its rows hold app.Corrected, and app.RobotMoved declares it now`},
		},
		"a message gone": {
			func(l *pdgen.Lock) {
				delete(l.Kinds, "correct")
				delete(l.Kinds, "retract")
				delete(l.Messages, "app.Corrected")
			},
			[]string{
				`kind "correct": its rows hold app.Corrected, and no message declares it now`,
				`kind "retract": its rows hold app.Corrected, and no message declares it now`,
			},
		},
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			x := require.New(t)

			next := locked()
			tc.edit(next)

			_, err := locked().Admit(next)
			var lost *pdgen.ErrLock
			x.ErrorAs(err, &lost)
			x.Equal(tc.want, lost.Lost, "a line for each kind, and none for the message whose kinds say it")
		})
	}
}

// TestALockIsReadAsItIsWritten: a lock reads back as the lock that was
// written, and a key it does not know is refused rather than dropped -- one
// dropped is gone from the lock written back.
func TestALockIsReadAsItIsWritten(t *testing.T) {
	x := require.New(t)

	v, err := pdgen.ReadLock(locked().Marshal())
	x.NoError(err)
	x.Equal(locked(), v)

	v, err = pdgen.ReadLock([]byte(" \n"))
	x.NoError(err)
	x.Equal(&pdgen.Lock{}, v, "none at all")

	_, err = pdgen.ReadLock([]byte(`{"kinds": {}, "later": {}}`))
	x.ErrorContains(err, `unknown field "later"`)

	_, err = pdgen.ReadLock([]byte(`{"messages": {"app.Corrected": {"1": {"json": "event", "kind": "bytes", "since": "v2"}}}}`))
	x.ErrorContains(err, `unknown field "since"`, "nor of a field")

	_, err = pdgen.ReadLock([]byte(`{"kinds": {}} {"kinds": {}}`))
	x.Error(err, "two locks in one")

	_, err = pdgen.ReadLock([]byte(`{"version": 2, "kinds": {}}`))
	x.ErrorContains(err, "is of version 2, and this payday knows none past 1")
}

// moved is a schema whose one event message holds `body`.
func moved(t *testing.T, body string) *pdgen.Schema {
	t.Helper()

	s, err := readAs(t, "fleet", past(t, `
message Moved {
  option (payday.event) = {kinds: "robot.move"};
`+body+`
}
`))
	require.NoError(t, err)
	require.Len(t, s.Events, 1)

	return s
}

// movedApart is the message the rows of the tests below are written with: two
// fields in no `oneof`, and one of two.
const movedApart = `
  bytes robot = 1;
  string bay = 2;
  string road = 3;
  Leg leg = 4;
  oneof who {
    bytes by = 5;
    string rule = 6;
  }
  message Leg {
    string from = 1;
    string to = 2;
  }
`

// TestALockKeepsFieldsOutOfAOneof: a row holds what the schema it was written
// with let it hold together, so a field goes into no `oneof` it was not in --
// the JSON of a row that holds two members of one is refused as it is read --
// while a `oneof` takes a new field, and a field goes out of one, with every
// row written before still read (payday#603).
func TestALockKeepsFieldsOutOfAOneof(t *testing.T) {
	was := moved(t, movedApart)

	// Through its file, as the next generation has it.
	lock, err := pdgen.ReadLock(pdgen.EventsLock(was).Marshal())
	require.NoError(t, err)

	// Rows as the old schema writes them: both fields that were apart, and
	// each member of the `oneof`.
	rows := []string{}
	for _, v := range []string{
		`{"robot": "AQ==", "bay": "b1", "road": "r1", "leg": {"from": "x", "to": "y"}, "by": "Ag=="}`,
		`{"bay": "b1", "road": "r1", "rule": "night"}`,
	} {
		m := dynamicpb.NewMessage(was.Events[0].Message.Desc)
		require.NoError(t, protojson.Unmarshal([]byte(v), m))
		b, err := protojson.Marshal(m)
		require.NoError(t, err)
		require.JSONEq(t, v, string(b))
		rows = append(rows, string(b))
	}

	for name, tc := range map[string]struct {
		body string
		// in is the `oneof` of some of the fields in the lock written back.
		in map[int32]string
	}{
		"as it was": {movedApart, map[int32]string{2: "", 5: "who", 6: "who"}},
		"a field added to a oneof": {
			`
  bytes robot = 1;
  string bay = 2;
  string road = 3;
  Leg leg = 4;
  oneof who {
    bytes by = 5;
    string rule = 6;
    string plan = 7;
  }
  message Leg {
    string from = 1;
    string to = 2;
  }
`, map[int32]string{2: "", 5: "who", 6: "who", 7: "who"},
		},
		"a oneof of new fields": {
			movedApart + `
  oneof why {
    string order = 7;
    string fault = 8;
  }
`, map[int32]string{5: "who", 7: "why", 8: "why"},
		},
		"a field taken out of a oneof": {
			`
  bytes robot = 1;
  string bay = 2;
  string road = 3;
  Leg leg = 4;
  oneof who {
    bytes by = 5;
  }
  string rule = 6;
  message Leg {
    string from = 1;
    string to = 2;
  }
`, map[int32]string{5: "who", 6: ""},
		},
		"a oneof taken apart": {
			`
  bytes robot = 1;
  string bay = 2;
  string road = 3;
  Leg leg = 4;
  bytes by = 5;
  string rule = 6;
  message Leg {
    string from = 1;
    string to = 2;
  }
`, map[int32]string{5: "", 6: ""},
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)

			now := moved(t, tc.body)
			v, err := lock.Admit(pdgen.EventsLock(now))
			x.NoError(err)
			for n, want := range tc.in {
				x.Equal(want, v.Messages["fleet.Moved"][n].Oneof, "the oneof of %d", n)
			}

			for _, row := range rows {
				m := dynamicpb.NewMessage(now.Events[0].Message.Desc)
				x.NoError(protojson.Unmarshal([]byte(row), m))
				b, err := protojson.Marshal(m)
				x.NoError(err)
				x.JSONEq(row, string(b), "a row does not read as it was written")
			}
		})
	}

	for name, tc := range map[string]struct {
		body string
		want []string
		// unread is that a row above does not read by this schema.
		unread bool
	}{
		"two fields put in a new oneof": {
			`
  bytes robot = 1;
  oneof way {
    string bay = 2;
    string road = 3;
  }
  Leg leg = 4;
  oneof who {
    bytes by = 5;
    string rule = 6;
  }
  message Leg {
    string from = 1;
    string to = 2;
  }
`, []string{
				"fleet.Moved (2): \"bay\" was in no `oneof`, and is in the `oneof` \"way\" now",
				"fleet.Moved (3): \"road\" was in no `oneof`, and is in the `oneof` \"way\" now",
			}, true,
		},
		"a field put in a oneof there is": {
			`
  bytes robot = 1;
  string bay = 2;
  Leg leg = 4;
  oneof who {
    bytes by = 5;
    string rule = 6;
    string road = 3;
  }
  message Leg {
    string from = 1;
    string to = 2;
  }
`, []string{"fleet.Moved (3): \"road\" was in no `oneof`, and is in the `oneof` \"who\" now"}, true,
		},
		"a field moved to another oneof": {
			`
  bytes robot = 1;
  string bay = 2;
  string road = 3;
  Leg leg = 4;
  oneof who {
    bytes by = 5;
  }
  oneof why {
    string rule = 6;
    string fault = 7;
  }
  message Leg {
    string from = 1;
    string to = 2;
  }
`, []string{"fleet.Moved (6): \"rule\" was in the `oneof` \"who\", and is in the `oneof` \"why\" now"}, false,
		},
		"two fields of a message it holds": {
			`
  bytes robot = 1;
  string bay = 2;
  string road = 3;
  Leg leg = 4;
  oneof who {
    bytes by = 5;
    string rule = 6;
  }
  message Leg {
    oneof end {
      string from = 1;
      string to = 2;
    }
  }
`, []string{
				"fleet.Moved.Leg (1): \"from\" was in no `oneof`, and is in the `oneof` \"end\" now",
				"fleet.Moved.Leg (2): \"to\" was in no `oneof`, and is in the `oneof` \"end\" now",
			}, true,
		},
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			x := require.New(t)

			now := moved(t, tc.body)
			_, err := lock.Admit(pdgen.EventsLock(now))
			var lost *pdgen.ErrLock
			x.ErrorAs(err, &lost)
			x.Equal(tc.want, lost.Lost)

			if tc.unread {
				m := dynamicpb.NewMessage(now.Events[0].Message.Desc)
				x.ErrorContains(protojson.Unmarshal([]byte(rows[0]), m), "oneof", "the row reads, and nothing had to refuse this")
			}
		})
	}

	t.Run("refused: a field taken out, and put back", func(t *testing.T) {
		x := require.New(t)

		// Rows written in between may hold it beside the others.
		apart, err := lock.Admit(pdgen.EventsLock(moved(t, `
  bytes robot = 1;
  string bay = 2;
  string road = 3;
  Leg leg = 4;
  oneof who {
    bytes by = 5;
  }
  string rule = 6;
  message Leg {
    string from = 1;
    string to = 2;
  }
`)))
		x.NoError(err)

		_, err = apart.Admit(pdgen.EventsLock(was))
		var lost *pdgen.ErrLock
		x.ErrorAs(err, &lost)
		x.Equal([]string{"fleet.Moved (6): \"rule\" was in no `oneof`, and is in the `oneof` \"who\" now"}, lost.Lost)
	})
}

// TestALockThatRecordsNoOneofIsNotHeldToOne: a lock with no version says
// nothing of any field's `oneof`, so one that is in a `oneof` now is not
// refused for it -- and the lock written back records them all, and holds the
// next change to them.
func TestALockThatRecordsNoOneofIsNotHeldToOne(t *testing.T) {
	x := require.New(t)

	was, err := pdgen.ReadLock([]byte(`{
  "kinds": {"robot.move": "fleet.Moved"},
  "messages": {
    "fleet.Moved": {
      "1": {"json": "robot", "kind": "bytes"},
      "2": {"json": "by", "kind": "bytes"},
      "3": {"json": "rule", "kind": "string"}
    }
  }
}`))
	x.NoError(err)

	now := pdgen.EventsLock(moved(t, "bytes robot = 1; oneof who { bytes by = 2; string rule = 3; }"))
	v, err := was.Admit(now)
	x.NoError(err, "a field that may always have been in its oneof was refused")
	x.Equal(now, v)
	x.Contains(string(v.Marshal()), "{\n  \"version\": 1,\n")

	_, err = v.Admit(pdgen.EventsLock(moved(t, "oneof who { bytes robot = 1; bytes by = 2; string rule = 3; }")))
	x.ErrorContains(err, "fleet.Moved (1): \"robot\" was in no `oneof`, and is in the `oneof` \"who\" now")
}

// TestAnOptionalFieldIsInNoOneof: the `oneof` protobuf makes up for a proto3
// `optional` field is not one a second field is ever in, so `optional` put on
// a field, or taken off, is no change to the lock.
func TestAnOptionalFieldIsInNoOneof(t *testing.T) {
	x := require.New(t)

	lock := func(field string) *pdgen.Lock {
		s, err := readFiles(t, map[string]string{
			"test/note.proto": "syntax = \"proto3\";\npackage fleet;\n" +
				"option go_package = \"example.com/app\";\nmessage Note {\n" + field + "\n}\n",
			"test/schema.proto": inPkg("fleet", "import \"test/note.proto\";\n"+past(t, `
message Noted {
  option (payday.event) = {};
  Note note = 1;
}
`)),
		})
		x.NoError(err)
		return pdgen.EventsLock(s)
	}

	plain, optional := lock("string text = 1;"), lock("optional string text = 1;")
	x.Equal(pdgen.LockField{JSON: "text", Kind: "string"}, optional.Messages["fleet.Note"][1])

	v, err := plain.Admit(optional)
	x.NoError(err)
	x.Equal(plain, v)
}
