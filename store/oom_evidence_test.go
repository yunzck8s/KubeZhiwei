package store

import (
	"reflect"
	"testing"
)

func TestOOMRecordWhereAuthorizedPagination(t *testing.T) {
	for _, tc := range []struct {
		filter OOMDumpRecordFilter
		where  string
		args   []any
	}{
		{OOMDumpRecordFilter{Cluster: "c", Namespace: "prod", AllowedNamespaces: []string{"prod", "dev"}, ServiceName: "app"},
			" WHERE cluster = $1 AND namespace = $2 AND namespace = ANY($3::text[]) AND service_name = $4",
			[]any{"c", "prod", []string{"prod", "dev"}, "app"}},
		{OOMDumpRecordFilter{Cluster: "c", IncludeUnattributed: true}, " WHERE (cluster = $1 OR cluster = '')", []any{"c"}},
		{OOMDumpRecordFilter{AllowedNamespaces: []string{}}, " WHERE namespace = ANY($1::text[])", []any{[]string{}}},
		{OOMDumpRecordFilter{}, "", []any{}},
	} {
		where, args := buildOOMRecordWhere(tc.filter)
		if where != tc.where || !reflect.DeepEqual(args, tc.args) {
			t.Errorf("incorrect filters before COUNT and LIMIT: %s %v", where, args)
		}
	}
}
