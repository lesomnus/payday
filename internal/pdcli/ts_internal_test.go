package pdcli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAContractIsImportedByTheNameItIsRenamedTo, however the generator that
// imports it quotes: protobuf-es with `"`, protoc-gen-orm-ts with `'`. Only
// the second half of a pair was wrong once a file came with the other quote:
// the contract was renamed and the import of it was not, and the page did not
// compile.
func TestAContractIsImportedByTheNameItIsRenamedTo(t *testing.T) {
	x := require.New(t)

	root := t.TempDir()
	for name, v := range map[string]string{
		"app/robot_svc.g_pb.ts": `import { file_app_payday_tenant_svc_g } from "./payday/tenant_svc.g_pb.js";` + "\n",
		"entities.g.ts": `import { RobotSchema } from './app/robot_pb.js'` + "\n" +
			`import { RobotService } from './app/robot_svc.g_pb.js'` + "\n",
		"entities.ts": `import * as orm from './entities.g.js'` + "\n",
	} {
		p := filepath.Join(root, name)
		x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		x.NoError(os.WriteFile(p, []byte(v), 0o644))
	}

	x.NoError(renameTs(root))

	for name, want := range map[string]string{
		"app/robot_svc_pb.ts": `import { file_app_payday_tenant_svc_g } from "./payday/tenant_svc_pb.js";` + "\n",
		"entities.g.ts": `import { RobotSchema } from './app/robot_pb.js'` + "\n" +
			`import { RobotService } from './app/robot_svc_pb.js'` + "\n",
		"entities.ts": `import * as orm from './entities.g.js'` + "\n",
	} {
		b, err := os.ReadFile(filepath.Join(root, name))
		x.NoError(err)
		x.Equal(want, string(b), name)
	}
	x.NoFileExists(filepath.Join(root, "app", "robot_svc.g_pb.ts"))
}
