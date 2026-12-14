package generate

import (
	"io"
	"strings"

	"github.com/Duncaen/go-ninja"
)

// defaultTarget is a custom Node for the ninja default statement
type defaultTarget struct {
	targets []string
}

func (d defaultTarget) WriteTo(w io.Writer) (int64, error) {
	line := "default " + strings.Join(d.targets, " ") + "\n"
	written, err := io.WriteString(w, line)
	return int64(written), err
}

func (d defaultTarget) RequiredVersion() ninja.Version {
	return ninja.Version(0)
}

func addNinjaRules(file *ninja.File, msvc, launcher bool) {
	cc, cxx := "$cc", "$cxx"
	if msvc {
		cc, cxx = `"$cc"`, `"$cxx"`
	}
	if launcher {
		cc, cxx = "$cc_compile", "$cxx_compile"
	}
	if msvc {
		// Ninja starts Windows commands directly. set and && need cmd.exe.
		const english = `cmd /d /c set "VSLANG=1033"&& `
		*file = append(*file,
			ninja.Rule{
				Name: "cc", Command: english + cc + ` @"$object.rsp"`, Rspfile: "$object.rsp", RspfileContent: "$args", Deps: ninja.DepsMSVC,
				MSVCDepsPrefix: "Note: including file:", Description: "CC $out",
			},
			ninja.Rule{
				Name: "cxx", Command: english + cxx + ` @"$object.rsp"`, Rspfile: "$object.rsp", RspfileContent: "$args", Deps: ninja.DepsMSVC,
				MSVCDepsPrefix: "Note: including file:", Description: "CXX $out",
			},
			ninja.Rule{Name: "link", Command: `"$link" @$out.rsp`, Rspfile: "$out.rsp", RspfileContent: "$args", Description: "LINK $out"},
			ninja.Rule{Name: "link_shared", Command: `"$link" @$out.rsp`, Rspfile: "$out.rsp", RspfileContent: "$args", Description: "LINK_SHARED $out"},
			ninja.Rule{Name: "ar", Command: `"$ar" $args`, Description: "LIB $out"},
			ninja.Rule{Name: "header_unit", Command: english + `"$cxx" @$out.rsp`, Deps: ninja.DepsMSVC, MSVCDepsPrefix: "Note: including file:", Rspfile: "$out.rsp", RspfileContent: "$huflags", Description: "HEADER_UNIT $out"},
		)
	} else {
		// ar updates archives in place and would keep removed members.
		archive := "rm -f -- $out && $ar $args"
		if hostWindows {
			archive = `cmd /d /c (if exist "$archive\*" exit /b 1) && (if exist "${archive}.clue-tmp" (if exist "${archive}.clue-tmp\*" exit /b 1 & del /f /q "${archive}.clue-tmp" & if exist "${archive}.clue-tmp" exit /b 1)) && $ar $args && move /y "${archive}.clue-tmp" "$archive" > nul`
		}
		*file = append(*file,
			ninja.Rule{
				Name: "cc", Command: cc + " @\"$object.rsp\"", Rspfile: "$object.rsp", RspfileContent: "$args",
				Depfile: "$depfile", Deps: ninja.DepsGCC, Description: "CC $out",
			},
			ninja.Rule{
				Name: "cxx", Command: cxx + " @\"$object.rsp\"", Rspfile: "$object.rsp", RspfileContent: "$args",
				Depfile: "$depfile", Deps: ninja.DepsGCC, Description: "CXX $out",
			},
			ninja.Rule{
				Name: "module_partition", Command: "$cxx @$out.rsp", Rspfile: "$out.rsp",
				RspfileContent: "$args", Description: "CXX_MODULE_PARTITION $out",
			},
			ninja.Rule{Name: "link", Command: "$cxx @$out.rsp", Rspfile: "$out.rsp", RspfileContent: "$args", Description: "LINK $out"},
			ninja.Rule{Name: "link_c", Command: "$cc @$out.rsp", Rspfile: "$out.rsp", RspfileContent: "$args", Description: "LINK $out"},
			ninja.Rule{Name: "link_shared", Command: "$cxx @$out.rsp", Rspfile: "$out.rsp", RspfileContent: "$args", Description: "LINK_SHARED $out"},
			ninja.Rule{Name: "link_shared_c", Command: "$cc @$out.rsp", Rspfile: "$out.rsp", RspfileContent: "$args", Description: "LINK_SHARED $out"},
			ninja.Rule{Name: "ar", Command: archive, Description: "AR $out"},
			ninja.Rule{Name: "header_unit", Command: "$cxx @$out.rsp", Depfile: "$out.d", Deps: ninja.DepsGCC, Rspfile: "$out.rsp", RspfileContent: "$huflags", Description: "HEADER_UNIT $out"},
		)
	}
	*file = append(*file, ninja.Rule{
		// Restat: a fetch that finds the checkout current leaves its files as
		// they are, so editing clue.cue does not rebuild the dependency.
		Name: "fetch_dep", Command: "$clue -target $platform deps fetch $dep", Description: "FETCH $dep", Restat: true,
	}, ninja.Rule{
		Name: "external_dep", Command: "$clue -quiet -variant $variant -target $platform deps build $dep", Description: "EXTERNAL $dep", Restat: true,
	}, ninja.Rule{
		Name: "custom", Command: "$cmd", Description: "CUSTOM $target",
	}, ninja.Rule{
		// clue builds the host targets of a cross build for the machine running it.
		Name: "host_target", Command: "$clue -quiet -variant $variant build $target", Description: "HOST $target", Restat: true,
	})
}
