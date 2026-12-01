package once_20261201_release_group_repair

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/testutil"
)

func TestOnce20261201ReleaseGroupRepair(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Once 20261201 Release Group Repair Suite")
}

var _ = BeforeSuite(func() { DeferCleanup(testutil.InstallSlog()) })
