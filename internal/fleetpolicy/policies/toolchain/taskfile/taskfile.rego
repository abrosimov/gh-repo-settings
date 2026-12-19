# A Taskfile at the repository root, under any name Task itself looks for.
package fleet.toolchain.taskfile

taskfiles := {
	"Taskfile.yml",
	"taskfile.yml",
	"Taskfile.yaml",
	"taskfile.yaml",
	"Taskfile.dist.yml",
	"taskfile.dist.yml",
	"Taskfile.dist.yaml",
	"taskfile.dist.yaml",
}

violation contains v if {
	not has_taskfile
	v := {
		"rule": "taskfile",
		"file": "",
		"line": 0,
		"message": "no Taskfile at the repository root: the run steps call Task targets, which a Taskfile defines",
	}
}

has_taskfile if {
	some file in input.files
	file in taskfiles
}
