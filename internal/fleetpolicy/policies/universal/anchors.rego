# No YAML anchors or aliases in a workflow file.
package fleet.universal

violation contains v if {
	some workflow in input.workflows
	some anchor in workflow.anchors
	anchor.kind == "anchor"
	v := {
		"rule": "yaml-anchors",
		"file": workflow.file,
		"line": anchor.line,
		"message": sprintf("YAML anchor &%s: write the value out where it is used", [anchor.name]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some anchor in workflow.anchors
	anchor.kind == "alias"
	v := {
		"rule": "yaml-anchors",
		"file": workflow.file,
		"line": anchor.line,
		"message": sprintf("YAML alias *%s: write the value out where it is used", [anchor.name]),
	}
}
