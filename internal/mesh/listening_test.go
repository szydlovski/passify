package mesh

import (
	"slices"
	"testing"
)

func TestListeningPorts(t *testing.T) {
	tcp := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0
   1: 0100007F:1A0B 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2 1 0000000000000000 100 0 0 10 0
   2: 0B0012AC:1538 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 3 1 0000000000000000 100 0 0 10 0
   3: 0B0012AC:1F90 0A0012AC:C350 01 00000000:00000000 00:00000000 00000000     0        0 4 1 0000000000000000 100 0 0 10 0
`
	if got := ListeningPorts([]byte(tcp)); !slices.Equal(got, []int{5432, 8080}) {
		t.Fatalf("tcp: %v", got)
	}
	tcp6 := `  sl  local_address                         remote_address                        st
   0: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A
   1: 00000000000000000000000001000000:2328 00000000000000000000000000000000:0000 0A
   2: 0000000000000000FFFF00000100007F:2329 00000000000000000000000000000000:0000 0A
`
	if got := ListeningPorts([]byte(tcp6)); !slices.Equal(got, []int{3000}) {
		t.Fatalf("tcp6: %v", got)
	}
}

func TestMergePorts(t *testing.T) {
	if got := mergePorts([]int{80, 5432}, []int{5432, 22}); !slices.Equal(got, []int{22, 80, 5432}) {
		t.Fatal(got)
	}
}
