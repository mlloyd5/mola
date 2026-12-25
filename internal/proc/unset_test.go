package proc

import "testing"

func TestUnsetAppliesToInheritedVariablesOnly(t *testing.T) {
	t.Setenv("MOLA_T_GONE", "inherited")
	t.Setenv("MOLA_T_SET", "inherited")
	t.Setenv("MOLA_T_KEPT", "inherited")
	r, err := Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", `echo "${MOLA_T_GONE-none} $MOLA_T_SET $MOLA_T_KEPT"`},
		Env: []string{"MOLA_T_SET=agent"}, Unset: []string{"MOLA_T_GONE", "MOLA_T_SET"}})
	if err != nil || r.Stdout != "none agent inherited\n" {
		t.Fatalf("%q %v", r.Stdout, err)
	}
}
