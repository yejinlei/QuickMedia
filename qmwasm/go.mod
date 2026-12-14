module github.com/yejinlei/quickmedia/qmwasm

go 1.26.0

require github.com/yejinlei/quickmedia v0.3.0

// qmwasm lives inside the quickmedia repository, so resolve the dependency from
// the parent directory rather than a published tag. This keeps the wasm build
// working from a checkout without a go.work file present.
replace github.com/yejinlei/quickmedia => ../
