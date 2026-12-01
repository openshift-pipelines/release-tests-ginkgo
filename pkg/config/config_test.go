package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTempDirCleanupIsProcessLocal(t *testing.T) {
	const child = "CONFIG_TEMP_DIR_CLEANUP_CHILD"
	if os.Getenv(child) == "1" {
		path, err := TempFile("probe")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("child"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RemoveTempDir(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
			t.Fatalf("child scratch directory still present or inaccessible: %v", err)
		}
		return
	}

	path, err := TempFile("probe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := RemoveTempDir(); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(path, []byte("parent"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTempDirCleanupIsProcessLocal$")
	command.Env = append(os.Environ(), child+"=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("child cleanup failed: %v\n%s", err, output)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("parent scratch file lost after child cleanup: %v", err)
	}
	if string(data) != "parent" {
		t.Fatalf("parent scratch file changed to %q", data)
	}
}

func TestKubeconfigDefaultIsEmpty(t *testing.T) {
	if os.Getenv("CONFIG_EMPTY_KUBECONFIG_HELPER") == "1" {
		if Flags.Kubeconfig != "" {
			t.Fatalf("Kubeconfig = %q, want empty standard-loading override", Flags.Kubeconfig)
		}
		return
	}

	command := exec.Command(os.Args[0], "-test.run=^TestKubeconfigDefaultIsEmpty$")
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "KUBECONFIG=") {
			command.Env = append(command.Env, value)
		}
	}
	command.Env = append(command.Env, "CONFIG_EMPTY_KUBECONFIG_HELPER=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("helper process failed: %v\n%s", err, output)
	}
}

func TestCommandLineFlags(t *testing.T) {
	if os.Getenv("CONFIG_FLAG_HELPER") == "1" {
		if Flags.Kubeconfig != "/tmp/hub" {
			t.Fatalf("Kubeconfig = %q", Flags.Kubeconfig)
		}
		if Flags.Context != "hub-context" {
			t.Fatalf("Context = %q", Flags.Context)
		}
		if Flags.Cluster != "hub-cluster" {
			t.Fatalf("Cluster = %q", Flags.Cluster)
		}
		wantSpokes := []string{"spoke-1", "spoke-2", "spoke-3"}
		if !reflect.DeepEqual([]string(Flags.SpokeKubeconfigs), wantSpokes) {
			t.Fatalf("SpokeKubeconfigs = %#v, want %#v", Flags.SpokeKubeconfigs, wantSpokes)
		}
		wantContexts := []string{"context-1", "context-2", "context-3"}
		if !reflect.DeepEqual([]string(Flags.SpokeContexts), wantContexts) {
			t.Fatalf("SpokeContexts = %#v, want %#v", Flags.SpokeContexts, wantContexts)
		}
		return
	}

	command := exec.Command(os.Args[0],
		"-test.run=^TestCommandLineFlags$",
		"-kubeconfig=/tmp/hub",
		"-context=hub-context",
		"-cluster=hub-cluster",
		"-spoke-kubeconfig=spoke-1",
		"-spoke-kubeconfig=spoke-2,spoke-3",
		"-spoke-context=context-1",
		"-spoke-context=context-2,context-3",
	)
	command.Env = append(os.Environ(), "CONFIG_FLAG_HELPER=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("helper process failed: %v\n%s", err, output)
	}
}
