package config

import (
	"io"
	"os"
	"time"

	"github.com/AlexanderTal/order-service/internal/app/config/section"
	"github.com/AlexanderTal/order-service/internal/app/constant"
	msentry "github.com/AlexanderTal/order-service/internal/app/monitor/sentry"
	mtracelog "github.com/AlexanderTal/order-service/internal/app/monitor/tracelog"
	"github.com/joho/godotenv"
	"github.com/kelseyhightower/envconfig"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type Config struct {
	Repository section.Repository
	Processor  section.Processor
	Monitor    section.Monitor
	Client     section.Client
	Broker     section.Broker
}

var Root Config

type LoadArgs struct {
	Output          io.Writer `json:"-"`
	EnableSimpleLog bool
}

func createLogger(args LoadArgs) zerolog.Logger {
	out := args.Output
	if out == nil {
		out = os.Stdout
	}

	var logger zerolog.Logger
	if args.EnableSimpleLog {
		logger = zerolog.New(zerolog.ConsoleWriter{Out: out, TimeFormat: time.RFC3339}).
			Hook(mtracelog.Hook{}).
			With().Timestamp().Logger()
	} else {
		logger = zerolog.New(out).
			Hook(mtracelog.Hook{}).
			With().Timestamp().Logger()
	}

	return logger
}

func Load(args LoadArgs) {
	logger := createLogger(args)
	log.Logger = logger.Level(zerolog.DebugLevel)

	log.Debug().Msg("Logger initialized with Debug level")

	if err := godotenv.Load(); err != nil {
		log.Warn().Err(err).Msg("failed to load .env file")
	}

	if err := envconfig.Process("APP", &Root); err != nil {
		log.Fatal().Err(err).Msg("failed to process env config")
	}

	level, err := zerolog.ParseLevel(Root.Monitor.LogLevel)
	if err != nil {
		level = zerolog.InfoLevel
		log.Warn().Str("log_level", Root.Monitor.LogLevel).Msg("invalid log level, defaulting to info")
	}

	if args.Output == nil {
		args.Output = os.Stdout
	}

	w, ok := msentry.Init(Root.Monitor.Sentry, msentry.Options{
		ServiceName: constant.AppName,
		Environment: Root.Monitor.Environment,
		Release:     constant.Version,
	})
	if ok {
		args.Output = zerolog.MultiLevelWriter(args.Output, w)
	}

	log.Logger = createLogger(args).Level(level)
	log.Info().Str("log_level", level.String()).Msg("Logger re-initialized with config level")
}
