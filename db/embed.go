package db

import (
	"embed"
	"io/fs"
)

//go:embed v2/migrations
var files embed.FS

var Migrations, _ = fs.Sub(files, "v2/migrations")
