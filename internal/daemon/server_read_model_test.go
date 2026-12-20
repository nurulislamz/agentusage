package daemon

import (
	"testing"
)

func TestComputeReadModel_Empty(t *testing.T) {
	svc := &Service{}
	res := svc.computeReadModel(ReadModelRequest{
		Accounts: nil,
	})
	if len(res) != 0 {
		t.Errorf("computeReadModel = %+v, want empty map", res)
	}
}
