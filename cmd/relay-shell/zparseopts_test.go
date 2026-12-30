package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestZparseoptsFailurePreservesCaller(t *testing.T) {
	for _, spec := range []string{"-F a b", "a x:", "a b=a a=c", "a=bad[index]", "a=$(false)", "a=", "a=pipestatus", "-M a=b b=a", "a=opts", "a=RLSH_OPTION_INT", "a -z=bad[index]"} {
		t.Run(spec, func(t *testing.T) {
			m := &machine{args: []string{"-a", "-x"}, arrays: map[string][]string{"RLSH_OPT": {"old"}}, assoc: map[string]map[string]string{"opts": {"x": "keep"}}, types: map[string]string{"RLSH_OPTION_INT": "int"}}
			args := append([]string{"-D", "-a", "RLSH_OPT", "-A", "opts"}, strings.Fields(spec)...)
			if err := m.parseOptions(args); err == nil {
				t.Fatal("accepted invalid option or output")
			}
			if !reflect.DeepEqual(m.args, []string{"-a", "-x"}) || !reflect.DeepEqual(m.arrays, map[string][]string{"RLSH_OPT": {"old"}}) || !reflect.DeepEqual(m.assoc, map[string]map[string]string{"opts": {"x": "keep"}}) {
				t.Fatal("partial assignment")
			}
		})
	}
}
func TestZparseoptsSizeLimit(t *testing.T) {
	m := &machine{args: []string{"-" + strings.Repeat("a", maxArraySize+1)}}
	if err := m.parseOptions([]string{"-D", "a+=RLSH_OPT"}); err == nil || len(m.args) != 1 || m.arrays != nil {
		t.Fatal("accepted oversized cluster or changed caller")
	}
}
