module github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer

go 1.27

require github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk v1.0.15

require gopkg.in/yaml.v3 v3.0.1 // indirect

replace github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk => ../../vendor/github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk

replace github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go => ../../plugins.go
