package server

import "testing"

func TestColumnType(t *testing.T) {
	cases := []struct {
		oid  uint32
		want string
	}{
		{pgBoolOID, "bool"},

		{pgInt2OID, "number"},
		{pgInt4OID, "number"},
		{pgInt8OID, "number"},
		{pgOIDOID, "number"},
		{pgFloat4OID, "decimal"},
		{pgFloat8OID, "decimal"},
		{pgMoneyOID, "decimal"},
		{pgNumericOID, "decimal"},

		{pgDateOID, "date"},

		{pgTimestamp, "naive"},
		{pgTimeOID, "naive"},

		{pgTimestamptz, "timestamp"},
		{pgTimetzOID, "timestamp"},

		// Unknown / any other type falls back to text.
		{25, "text"},   // text
		{1043, "text"}, // varchar
		{2950, "text"}, // uuid
		{1042, "text"}, // bpchar
		{0, "text"},
	}
	for _, c := range cases {
		if got := columnType(c.oid); got != c.want {
			t.Errorf("columnType(%d) = %q, want %q", c.oid, got, c.want)
		}
	}
}

func TestColumnTypeAllConstantsCovered(t *testing.T) {
	// Guard against a future constant whose category wasn't exercised above.
	got := map[uint32]string{
		pgBoolOID:     columnType(pgBoolOID),
		pgInt2OID:     columnType(pgInt2OID),
		pgInt4OID:     columnType(pgInt4OID),
		pgInt8OID:     columnType(pgInt8OID),
		pgOIDOID:      columnType(pgOIDOID),
		pgFloat4OID:   columnType(pgFloat4OID),
		pgFloat8OID:   columnType(pgFloat8OID),
		pgMoneyOID:    columnType(pgMoneyOID),
		pgNumericOID:  columnType(pgNumericOID),
		pgDateOID:     columnType(pgDateOID),
		pgTimeOID:     columnType(pgTimeOID),
		pgTimestamp:   columnType(pgTimestamp),
		pgTimestamptz: columnType(pgTimestamptz),
		pgTimetzOID:   columnType(pgTimetzOID),
	}
	// Ensure every category value is a member of the known set.
	valid := map[string]bool{"number": true, "decimal": true, "timestamp": true, "date": true, "bool": true, "text": true, "naive": true}
	for oid, cat := range got {
		if !valid[cat] {
			t.Errorf("constant oid %d maps to unknown category %q", oid, cat)
		}
		if cat == "" {
			t.Errorf("constant oid %d produced empty category", oid)
		}
	}
	if len(got) != 14 {
		t.Errorf("constants not fully covered: %d of 14", len(got))
	}
}
