// Marks usagedash-ui as its own module so `go build ./...` in the backend never
// walks node_modules. There is no Go code here.
module usagedash-ui

go 1.26
