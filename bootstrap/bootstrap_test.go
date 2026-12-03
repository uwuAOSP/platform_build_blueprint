package bootstrap

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/blueprint"
	"github.com/google/blueprint/pathtools"
)

type testConfig struct {
	outDir string
}

func (t *testConfig) HostToolDir() string {
	return filepath.Join(t.outDir, "host")
}

func (t *testConfig) SoongOutDir() string {
	return filepath.Join(t.outDir, "soong")
}

func (t *testConfig) OutDir() string {
	return t.outDir
}

func (t *testConfig) DebugCompilation() bool {
	return false
}

func (t *testConfig) RunGoTests() bool {
	return true
}

func (t *testConfig) Subninjas() []string {
	panic("implement me")
}

func (t *testConfig) PrimaryBuilderInvocations() []PrimaryBuilderInvocation {
	panic("implement me")
}

func (t *testConfig) IsBootstrap() bool {
	return true
}

func (t *testConfig) IsActionSandboxedBuild() bool {
	return false
}

func (t *testConfig) UsesExtraDevBuildRbeActions() bool {
	return false
}

func (t *testConfig) UseRBE() bool {
	return false
}

var _ BootstrapConfig = &testConfig{}

func TestBootstrap(t *testing.T) {
	ctx := blueprint.NewContext()
	ctx.CaptureBuildParams()
	ctx.MockFileSystem(map[string][]byte{
		"Android.bp": []byte(`
			bootstrap_go_package {
				name: "a",
				pkgPath: "a",
				srcs: ["a.go"],
				testSrcs: ["a_test.go"],
			}

			bootstrap_go_package {
				name: "b",
				pkgPath: "b",
				srcs: ["b.go"],
				deps: ["a"],
				testSrcs: ["b_test.go"],
			}

			bootstrap_go_package {
				name: "c",
				pkgPath: "c",
				srcs: ["c.go"],
				deps: ["a"],
				// c has no tests
			}

			bootstrap_go_package {
				name: "d",
				pkgPath: "d",
				srcs: ["d.go"],
				testSrcs: ["d_test.go"],
			}

			bootstrap_go_package {
				name: "e",
				pkgPath: "e",
				srcs: ["e.go"],
				testSrcs: ["e_test.go"],
				deps: ["d"],
			}

			blueprint_go_binary {
				name: "bin",
				srcs: ["bin.go"],
				deps: ["b", "c", "d", "e"],
				testSrcs: ["bin_test.go"],
			}
		`),
	})

	ctx.RegisterModuleType("bootstrap_go_package", newGoPackageModuleFactory())
	ctx.RegisterModuleType("blueprint_go_binary", newGoBinaryModuleFactory())

	config := &testConfig{
		outDir: t.TempDir(),
	}

	_, errs := ctx.ParseBlueprintsFiles("Android.bp", config)
	if len(errs) > 0 {
		t.Errorf("unexpected parse errors:")
		for _, err := range errs {
			t.Errorf("  %s", err)
		}
		t.FailNow()
	}

	_, errs = ctx.ResolveDependencies(config)
	if len(errs) > 0 {
		t.Errorf("unexpected dep errors:")
		for _, err := range errs {
			t.Errorf("  %s", err)
		}
		t.FailNow()
	}

	_, errs = ctx.PrepareBuildActions(config)
	if len(errs) > 0 {
		t.Errorf("unexpected prepare actions errors:")
		for _, err := range errs {
			t.Errorf("  %s", err)
		}
		t.FailNow()
	}

	assertModule(t, ctx, config, expectedModuleInfo{
		name: "a",
	})
	assertModule(t, ctx, config, expectedModuleInfo{
		name:               "b",
		compileDeps:        []string{"a"},
		testValidationDeps: []string{"a/test/test.passed"},
	})
	assertModule(t, ctx, config, expectedModuleInfo{
		name:        "c",
		compileDeps: []string{"a"},
		// c has no tests so validation dependencies on dependency tests is via
		// the test.dependencies output
		testDependenciesValidationDeps: []string{"a/test/test.passed"},
	})
	assertModule(t, ctx, config, expectedModuleInfo{
		name: "d",
	})
	assertModule(t, ctx, config, expectedModuleInfo{
		name:               "e",
		compileDeps:        []string{"d"},
		testValidationDeps: []string{"d/test/test.passed"},
	})
	assertModule(t, ctx, config, expectedModuleInfo{
		name: "bin",
		// compileDeps should only include direct dependencies so that an explicit
		// import in a go source file of a transitive dependency fails.
		compileDeps: []string{"b", "c", "d", "e"},
		// linkDeps should include all transitive dependencies.
		linkDeps: []string{"a", "d", "b", "c", "e"},
		// test validation deps contains only the direct deps because the test rule of the direct
		// deps depends on the test rules of the transitive deps.
		testValidationDeps: []string{"b/test/test.passed", "c/test/test.dependencies",
			"d/test/test.passed", "e/test/test.passed"},
		installValidationDeps: []string{"bin/test/test.passed"},
	})
}

type expectedModuleInfo struct {
	name                           string
	compileDeps                    []string
	linkDeps                       []string
	testValidationDeps             []string
	testDependenciesValidationDeps []string
	installValidationDeps          []string
}

func assertModule(t *testing.T, ctx *blueprint.Context, config *testConfig, expected expectedModuleInfo) {
	t.Helper()
	m := moduleByName(ctx, expected.name)
	intermediatesDir := filepath.Join(config.SoongOutDir(), ".intermediates")
	compile := buildParamsForOutput(ctx, m, filepath.Join(intermediatesDir, expected.name, expected.name+".a"))
	link := buildParamsForOutput(ctx, m, filepath.Join(intermediatesDir, expected.name, expected.name))
	test := buildParamsForOutput(ctx, m, filepath.Join(intermediatesDir, expected.name, "test", "test.passed"))
	testDependencies := buildParamsForOutput(ctx, m, filepath.Join(intermediatesDir, expected.name, "test", "test.dependencies"))

	install := buildParamsForOutput(ctx, m, filepath.Join(config.HostToolDir(), expected.name))

	var wCompileDeps []string
	for _, dep := range expected.compileDeps {
		wCompileDeps = append(wCompileDeps, filepath.Join(intermediatesDir, dep, dep+".a"))
	}
	wCompileDeps = append(wCompileDeps, "stdlibImportcfgDeps")
	wCompileDeps = append(wCompileDeps, filepath.Join(intermediatesDir, expected.name, expected.name+".a.importcfg"))
	wCompileDeps = append(wCompileDeps, filepath.Join(intermediatesDir, expected.name, "go_package_metadata.json"))
	if g := compile.Implicits; !slices.Equal(g, wCompileDeps) {
		t.Errorf("expected %s compile deps %q, got %q", expected.name, wCompileDeps, g)
	}

	if link.Rule != nil {
		var wLinkDeps []string
		for _, dep := range expected.linkDeps {
			wLinkDeps = append(wLinkDeps, filepath.Join(intermediatesDir, dep, dep+".a"))
		}
		wLinkDeps = append(wLinkDeps, "stdlibImportcfgDeps", filepath.Join(intermediatesDir, expected.name, expected.name+".importcfg"))
		if g := link.Implicits; !slices.Equal(g, wLinkDeps) {
			t.Errorf("expected %s link deps %q, got %q", expected.name, wLinkDeps, g)
		}
	}

	// Verify importcfg content
	if len(expected.compileDeps) > 0 {
		importcfgFile := filepath.Join(intermediatesDir, expected.name, expected.name+".a.importcfg")
		importcfgParams := buildParamsForOutput(ctx, m, importcfgFile+".without_stdlib")
		content := importcfgParams.Args["content"]
		for _, pkgName := range expected.compileDeps {
			expectedLine := "packagefile " + pkgName + "=" + filepath.Join(intermediatesDir, pkgName, pkgName+".a")
			if !strings.Contains(content, expectedLine) {
				t.Errorf("expected %s importcfg to contain %q, got %q", expected.name, expectedLine, content)
			}
		}
	}

	if link.Rule != nil && len(expected.linkDeps) > 0 {
		importcfgFile := filepath.Join(intermediatesDir, expected.name, expected.name+".importcfg")
		importcfgParams := buildParamsForOutput(ctx, m, importcfgFile+".without_stdlib")
		content := importcfgParams.Args["content"]
		for _, pkgName := range expected.linkDeps {
			expectedLine := "packagefile " + pkgName + "=" + filepath.Join(intermediatesDir, pkgName, pkgName+".a")
			if !strings.Contains(content, expectedLine) {
				t.Errorf("expected %s link importcfg to contain %q, got %q", expected.name, expectedLine, content)
			}
		}
	}

	if g, w := test.Validations, pathtools.PrefixPaths(expected.testValidationDeps, intermediatesDir); !slices.Equal(g, w) {
		t.Errorf("expected %s test validation deps %q, got %q", expected.name, w, g)
	}

	if g, w := testDependencies.Validations, pathtools.PrefixPaths(expected.testDependenciesValidationDeps, intermediatesDir); !slices.Equal(g, w) {
		t.Errorf("expected %s test dependencies validation deps %q, got %q", expected.name, w, g)
	}

	if g, w := install.Validations, pathtools.PrefixPaths(expected.installValidationDeps, intermediatesDir); !slices.Equal(g, w) {
		t.Errorf("expected %s install validation deps %q, got %q", expected.name, w, g)
	}

}

func moduleByName(ctx *blueprint.Context, name string) blueprint.ModuleProxy {
	var ret blueprint.ModuleProxy
	ctx.VisitAllModuleProxies(func(module blueprint.ModuleProxy) {
		if ctx.ModuleName(module) == name {
			ret = module
		}
	})
	return ret
}

func buildParamsForOutput(ctx *blueprint.Context, module blueprint.ModuleProxy, output string) blueprint.BuildParams {
	buildParams := ctx.BuildParamsForModule(module)
	for _, b := range buildParams {
		if slices.Contains(b.Outputs, output) {
			return b
		}
	}
	return blueprint.BuildParams{}
}
