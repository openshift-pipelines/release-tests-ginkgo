package config

import (
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func TestCatalogSourceDefaultsAndOverrides(t *testing.T) {
	if want := os.Getenv("CONFIG_CATALOG_EXPECTED"); want != "" {
		got := fmt.Sprintf("%s/%s", Flags.CatalogSource, Flags.CatalogSourceOr("custom-operators"))
		if got != want {
			t.Fatalf("install/workload catalog = %q, want %q", got, want)
		}
		return
	}
	for _, tc := range []struct{ name, env, cli, want string }{
		{"defaults", "", "", "redhat-operators/custom-operators"},
		{"explicit released catalog", "redhat-operators", "", "redhat-operators/redhat-operators"},
		{"environment", "stage", "", "stage/stage"},
		{"CLI overrides environment", "stage", "candidate", "candidate/candidate"},
		{"CLI overrides fallback", "", "redhat-operators", "redhat-operators/redhat-operators"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CATALOG_SOURCE", tc.env)
			t.Setenv("CONFIG_CATALOG_EXPECTED", tc.want)
			args := []string{"-test.run=^TestCatalogSourceDefaultsAndOverrides$"}
			if tc.cli != "" {
				args = append(args, "-catalogsource="+tc.cli)
			}
			command := exec.CommandContext(t.Context(), os.Args[0], args...)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("helper process failed: %v\n%s", err, output)
			}
		})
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
