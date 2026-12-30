module github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator

go 1.27

require (
	github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk v1.0.18
	github.com/disintegration/imaging v1.6.2
	golang.org/x/image v0.49.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

replace github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk => ../../vendor/github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk
