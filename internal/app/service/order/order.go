package sorder

import (
	"context"
	"time"

	ccatalog "github.com/AlexanderTal/order-service/internal/app/client/catalog"
	"github.com/AlexanderTal/order-service/internal/app/entity"
	"github.com/AlexanderTal/order-service/internal/app/repository"
	"github.com/AlexanderTal/order-service/internal/app/service"
	"github.com/AlexanderTal/order-service/internal/pkg/broker"
	catalogv1 "github.com/AlexanderTal/order-service/internal/pkg/grpc/gen/catalog/v1"
	"github.com/gofrs/uuid"
	"github.com/rs/zerolog/log"
)

type srv struct {
	repoOrder       repository.Order
	catalogGrpc     ccatalog.Client
	busOrderCreated broker.Bus[entity.EventOrderCreated]
}

func NewService(
	repoOrder repository.Order,
	catalogGrpc ccatalog.Client,
	busOrderCreated broker.Bus[entity.EventOrderCreated],
) service.Order {
	return &srv{
		repoOrder:       repoOrder,
		catalogGrpc:     catalogGrpc,
		busOrderCreated: busOrderCreated,
	}
}

func (s *srv) Create(ctx context.Context, req entity.RequestOrderCreate) (entity.Order, error) {
	guids := make([]string, len(req.Items))
	for i, item := range req.Items {
		guids[i] = item.ProductGUID.String()
	}

	resp, err := s.catalogGrpc.GetProducts(ctx, &catalogv1.GetProductsRequest{Guids: guids})
	if err != nil {
		return entity.Order{}, err
	}

	if len(resp.MissingGuids) > 0 {
		return entity.Order{}, entity.ErrIncorrectParameters
	}

	priceMap := make(map[string]int64, len(resp.Products))
	for _, p := range resp.Products {
		priceMap[p.Guid] = p.Price
	}

	now := time.Now()
	var totalPrice int64
	items := make([]entity.OrderItem, 0, len(req.Items))

	for _, itemReq := range req.Items {
		price, ok := priceMap[itemReq.ProductGUID.String()]
		if !ok {
			return entity.Order{}, entity.ErrIncorrectParameters
		}

		totalPrice += int64(itemReq.Quantity) * price

		itemGUID := uuid.Must(uuid.NewV4())
		items = append(items, entity.OrderItem{
			GUID:        itemGUID,
			ProductGUID: itemReq.ProductGUID,
			Quantity:    itemReq.Quantity,
			UnitPrice:   price,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
	}

	order := entity.Order{
		GUID:       uuid.Must(uuid.NewV4()),
		UserGUID:   req.UserGUID,
		TotalPrice: totalPrice,
		Currency:   req.Currency,
		Status:     "pending",
		CreatedAt:  now,
		UpdatedAt:  now,
		Items:      items,
	}

	if err := s.repoOrder.Create(ctx, order); err != nil {
		return entity.Order{}, err
	}

	var userGUID *string
	if order.UserGUID != nil {
		v := order.UserGUID.String()
		userGUID = &v
	}

	eventItems := make([]entity.EventOrderCreatedItem, len(order.Items))
	for i, item := range order.Items {
		eventItems[i] = entity.EventOrderCreatedItem{
			ProductGUID: item.ProductGUID.String(),
			Quantity:    item.Quantity,
			UnitPrice:   item.UnitPrice,
		}
	}

	ev := entity.EventOrderCreated{
		OrderGUID:  order.GUID.String(),
		UserGUID:   userGUID,
		Currency:   order.Currency,
		TotalPrice: order.TotalPrice,
		Items:      eventItems,
		CreatedAt:  order.CreatedAt.UTC().Format(time.RFC3339),
	}

	if err := s.busOrderCreated.Send(ctx, &ev,
		entity.BrokerHeaderOrderCreatedType(),
		entity.BrokerHeaderOrderCreatedEventID(),
	); err != nil {
		log.Error().Err(err).EmbedObject(ev).Msg("failed to publish order.created")
	}

	return order, nil
}

func (s *srv) GetByGUID(ctx context.Context, guid uuid.UUID) (entity.Order, error) {
	return s.repoOrder.GetByGUID(ctx, guid)
}

func (s *srv) Update(ctx context.Context, guid uuid.UUID, req entity.RequestOrderUpdate) (entity.Order, error) {
	var updatedOrder entity.Order

	err := s.repoOrder.InsideTx(ctx, func(txCtx context.Context) error {
		order, err := s.repoOrder.GetByGUID(txCtx, guid)
		if err != nil {
			return err
		}

		order.Status = req.Status
		order.UpdatedAt = time.Now()

		if err := s.repoOrder.Update(txCtx, order); err != nil {
			return err
		}

		updatedOrder = order
		return nil
	})
	if err != nil {
		return entity.Order{}, err
	}

	return updatedOrder, nil
}

func (s *srv) Delete(ctx context.Context, guid uuid.UUID) error {
	return s.repoOrder.InsideTx(ctx, func(txCtx context.Context) error {
		_, err := s.repoOrder.GetByGUID(txCtx, guid)
		if err != nil {
			return err
		}
		return s.repoOrder.Delete(txCtx, guid)
	})
}

func (s *srv) List(ctx context.Context, req entity.RequestOrderList) ([]entity.Order, error) {
	return s.repoOrder.List(ctx, req.Status, req.UserGUID)
}
