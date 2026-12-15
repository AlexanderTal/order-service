package cgrpc

import (
	"context"

	ccatalog "github.com/AlexanderTal/order-service/internal/app/client/catalog"
	"github.com/AlexanderTal/order-service/internal/app/entity"
	catalogv1 "github.com/AlexanderTal/order-service/internal/pkg/grpc/gen/catalog/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

var _ ccatalog.Client = (*client)(nil)

type client struct {
	raw catalogv1.CatalogServiceClient
}

func NewClient(address string) (ccatalog.Client, *grpc.ClientConn, error) {
	conn, err := grpc.NewClient(
		address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
	)
	if err != nil {
		return nil, nil, err
	}

	return &client{
		raw: catalogv1.NewCatalogServiceClient(conn),
	}, conn, nil
}

func (c *client) Ping(ctx context.Context) error {
	_, err := c.raw.GetProduct(ctx, &catalogv1.GetProductRequest{
		Guid: "00000000-0000-0000-0000-000000000000",
	})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil
		}
		return normalizeError(err)
	}
	return nil
}

func (c *client) GetProduct(ctx context.Context, req *catalogv1.GetProductRequest) (*catalogv1.GetProductResponse, error) {
	resp, err := c.raw.GetProduct(ctx, req)
	if err != nil {
		return nil, normalizeError(err)
	}
	return resp, nil
}

func (c *client) GetProducts(ctx context.Context, req *catalogv1.GetProductsRequest) (*catalogv1.GetProductsResponse, error) {
	resp, err := c.raw.GetProducts(ctx, req)
	if err != nil {
		return nil, normalizeError(err)
	}
	return resp, nil
}

var grpcCodeToAppError = map[codes.Code]error{
	codes.NotFound:        entity.ErrNotFound,
	codes.InvalidArgument: entity.ErrIncorrectParameters,
	codes.AlreadyExists:   entity.ErrAlreadyExists,
}

func normalizeError(err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return entity.ErrInternal
	}

	if appErr, exists := grpcCodeToAppError[st.Code()]; exists {
		return appErr
	}

	return entity.ErrInternal
}
