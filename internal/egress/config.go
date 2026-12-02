package egress

type Config struct {
	Profiles  []ProfileConfig  `mapstructure:"profiles"`
	Endpoints []EndpointConfig `mapstructure:"endpoints"`
}

type ProfileConfig struct {
	Name         string   `mapstructure:"name"`
	Mode         string   `mapstructure:"mode"`
	AllowDirect  bool     `mapstructure:"allow_direct"`
	DirectRegion string   `mapstructure:"direct_region"`
	Endpoints    []string `mapstructure:"endpoints"`
}

type EndpointConfig struct {
	ID              string `mapstructure:"id"`
	URL             string `mapstructure:"url"`
	Enabled         bool   `mapstructure:"enabled"`
	Region          string `mapstructure:"region"`
	Concurrency     int32  `mapstructure:"concurrency"`
	HealthTarget    string `mapstructure:"health_target"`
	CooldownSeconds int32  `mapstructure:"cooldown_seconds"`
	BytesPerMinute  int64  `mapstructure:"bytes_per_minute"`
}
