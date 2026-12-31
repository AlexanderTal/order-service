package builder

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"reflect"
	"sync"
	"syscall"

	ccatalog "github.com/AlexanderTal/order-service/internal/app/client/catalog"
	cgrpc "github.com/AlexanderTal/order-service/internal/app/client/catalog/grpc"
	"github.com/AlexanderTal/order-service/internal/app/config"
	"github.com/AlexanderTal/order-service/internal/app/constant"
	"github.com/AlexanderTal/order-service/internal/app/entity"
	rhandler "github.com/AlexanderTal/order-service/internal/app/handler/http"
	rhealth "github.com/AlexanderTal/order-service/internal/app/handler/http/health"
	horder "github.com/AlexanderTal/order-service/internal/app/handler/http/order"
	"github.com/AlexanderTal/order-service/internal/app/processor"
	rprocessor "github.com/AlexanderTal/order-service/internal/app/processor/http"
	mmonitor "github.com/AlexanderTal/order-service/internal/app/processor/monitor"
	"github.com/AlexanderTal/order-service/internal/app/repository"
	rcpostgres "github.com/AlexanderTal/order-service/internal/app/repository/conn/postgres"
	porder "github.com/AlexanderTal/order-service/internal/app/repository/order"
	"github.com/AlexanderTal/order-service/internal/app/service"
	sorder "github.com/AlexanderTal/order-service/internal/app/service/order"
	"github.com/AlexanderTal/order-service/internal/pkg/broker"
	"github.com/AlexanderTal/order-service/internal/pkg/broker/codec"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v2"
	"google.golang.org/grpc"
)

type Builder struct {
	cCtx *cli.Context
	ctx  context.Context
	wg   sync.WaitGroup
	err  error
	cfg  config.Config

	chErrors chan error

	connPostgres *rcpostgres.Client

	orderRepo repository.Order

	orderService service.Order

	healthHandler rhandler.Health
	orderHandler  rhandler.Order

	processors      []processor.Processor
	otelServiceName string

	catalogV1Client ccatalog.Client
	catalogGrpcConn *grpc.ClientConn

	kafkaClient     *broker.KafkaClient
	busOrderCreated broker.Bus[entity.EventOrderCreated]
}

func NewBuilder(cCtx *cli.Context) *Builder {
	ctx, cancelFunc := context.WithCancel(context.Background())

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	b := Builder{
		cCtx:     cCtx,
		ctx:      ctx,
		chErrors: make(chan error, 4096),
	}

	b.healthHandler = rhealth.NewHandler()

	go b.waitForSignal(sig, cancelFunc)
	go b.printErrors()

	return &b
}

func (b *Builder) BuildConfig() {
	b.exec(func(b *Builder) {
		b.buildConfig()
	})
}

func (b *Builder) BuildMonitorOpenTelemetry() {
	cfg := b.cfg.Monitor.OpenTelemetry
	if !cfg.Enabled {
		log.Warn().Msg("OpenTelemetry is disabled by config")
		return
	}

	b.exec(func(b *Builder) {
		proc, err := mmonitor.NewOpenTelemetryController(b.ctx, b.cfg.Monitor.Environment, cfg)
		if err != nil {
			b.err = fmt.Errorf("init OpenTelemetry: %w", err)
			return
		}
		b.processors = append(b.processors, proc)
		b.otelServiceName = constant.AppName
	})
}

func (b *Builder) Run() {
	if b.ctx.Err() != nil {
		log.Info().Msg("Shutdown during initialization")
		return
	}

	if b.err != nil {
		log.Fatal().Err(b.err).Msg("Failed to initialize application")
	}

	log.Info().Msg("Application initialized")
	defer log.Info().Msg("Application completed")

	for _, proc := range b.processors {
		proc.StartAsync(b.ctx, &b.wg)
	}

	b.wg.Wait()

	if b.catalogGrpcConn != nil {
		if err := b.catalogGrpcConn.Close(); err != nil {
			log.Error().Err(err).Msg("failed to close grpc connection")
		}
	}

	if b.connPostgres != nil {
		if err := b.connPostgres.Close(); err != nil {
			log.Error().Err(err).Msg("failed to close database connection")
		}
	}
}

////////////////////////////////////////////////////////////////////////////////
///// REPOSITORY CONNECTIONS ///////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

func (b *Builder) BuildRepoConnPostgres() {
	b.exec(func(b *Builder) {
		client, err := rcpostgres.NewClient(b.ctx, b.cfg.Repository.Postgres)
		if err != nil {
			b.err = err
			return
		}
		b.connPostgres = client
	})
}

////////////////////////////////////////////////////////////////////////////////
///// REPOSITORIES /////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

func (b *Builder) BuildRepoOrder() {
	b.exec(func(b *Builder) {
		b.orderRepo = porder.NewRepo(b.connPostgres)
	}, b.connPostgres)
}

func (b *Builder) BuildClientGrpcCatalogV1() {
	b.exec(func(b *Builder) {
		client, conn, err := cgrpc.NewClient(b.cfg.Client.Catalog.GrpcAddress)
		if err != nil {
			b.err = err
			return
		}
		b.catalogV1Client = client
		b.catalogGrpcConn = conn

		if err := client.Ping(b.ctx); err != nil {
			b.err = err
			return
		}
	})
}

////////////////////////////////////////////////////////////////////////////////
///// BROKER ///////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

func (b *Builder) BuildBrokerKafka() {
	b.exec(func(b *Builder) {
		cfg := b.cfg.Broker.Kafka

		kafkaClient, err := broker.NewKafkaClient(broker.KafkaConfig{
			Addresses:     cfg.Addresses,
			ConsumerGroup: cfg.ConsumerGroup,
			ClientID:      cfg.ClientID,
		})
		if err != nil {
			b.err = fmt.Errorf("init kafka client: %w", err)
			return
		}
		b.kafkaClient = kafkaClient

		topic := cfg.ModelOrder.Created.Topic
		group := broker.Coalesce(cfg.ModelOrder.Created.ConsumerGroup, cfg.ConsumerGroup)

		bus, err := broker.NewBus[entity.EventOrderCreated](
			kafkaClient,
			codec.NewCodecJson[entity.EventOrderCreated](),
			topic,
			group,
		)
		if err != nil {
			b.err = fmt.Errorf("init order created bus: %w", err)
			return
		}
		b.busOrderCreated = bus

		b.processors = append(b.processors, processor.ProcessorFunc(func(ctx context.Context, wg *sync.WaitGroup) {
			processor.WatchForShutdown(ctx, wg, processor.CloserFunc(b.kafkaClient.Close))
		}))
	})
}

////////////////////////////////////////////////////////////////////////////////
///// SERVICES /////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

func (b *Builder) BuildServiceOrder() {
	b.exec(func(b *Builder) {
		b.orderService = sorder.NewService(
			b.orderRepo,
			b.catalogV1Client,
			b.busOrderCreated,
		)
	}, b.orderRepo, b.catalogV1Client, b.busOrderCreated)
}

////////////////////////////////////////////////////////////////////////////////
///// HANDLERS /////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

func (b *Builder) BuildHandlerOrder() {
	b.exec(func(b *Builder) {
		b.orderHandler = horder.NewHandler(b.orderService)
	}, b.orderService)
}

////////////////////////////////////////////////////////////////////////////////
///// PROCESSORS ///////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

func (b *Builder) BuildProcHttp() {
	b.exec(func(b *Builder) {
		proc := rprocessor.NewHTTP(
			b.otelServiceName,
			b.healthHandler, b.orderHandler,
			b.cfg.Processor.WebServer,
		)
		b.processors = append(b.processors, proc)
	}, b.healthHandler, b.orderHandler)
}

////////////////////////////////////////////////////////////////////////////////
///// PRIVATE //////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

func (b *Builder) buildConfig() {
	args := config.LoadArgs{
		Output:          b.cCtx.App.Writer,
		EnableSimpleLog: b.cCtx.Bool("no-json"),
	}
	config.Load(args)
	b.cfg = config.Root
}

func (b *Builder) waitForSignal(sig chan os.Signal, cancelFunc func()) {
	s := <-sig
	log.Info().Str("signal", s.String()).Msg("Shutdown is requested")
	cancelFunc()
}

func (b *Builder) printErrors() {
	for err := range b.chErrors {
		log.Error().Err(err).Msg("Got new error")
	}
}

func (b *Builder) exec(cb func(b *Builder), requiredArgs ...any) {
	if b.err != nil || b.ctx.Err() != nil {
		return
	}

	for i, requiredArg := range requiredArgs {
		rv := reflect.ValueOf(requiredArg)
		if !rv.IsValid() {
			b.err = fmt.Errorf("BUG: required argument #%d is nil (check dependencies)", i)
			return
		}
		if rv.Type().Kind() == reflect.Struct || !rv.IsZero() {
			continue
		}
		b.err = fmt.Errorf("BUG: required %s, but empty", rv.Type().String())
		return
	}

	cb(b)
}
