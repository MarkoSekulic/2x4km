package handlers

import (
	"2x4km/notifications/config"
	"2x4km/notifications/repo"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/hex"
	"errors"
	"proto/notifications-service"
	"strings"

	"github.com/gocql/gocql"
	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type HandlerUtils struct {
}

type NotificationsHandler struct {
	notifications.UnimplementedNotificationsServiceServer
	repo  *repo.NotificationsRepository
	cfg   *config.NotificationConfig
	utils HandlerUtils
}

func InitHandler(repo *repo.NotificationsRepository, cfg *config.NotificationConfig, utils HandlerUtils) NotificationsHandler {
	return NotificationsHandler{repo: repo, cfg: cfg, utils: utils}
}

func (h NotificationsHandler) Greet(ctx context.Context, request *notifications.Empty) (*notifications.Empty, error) {
	return &notifications.Empty{}, nil
}

var tables = []string{
	"notifications_by_user",
	"notifications_by_user_type",
	"notifications_by_user_actor",
	"notifications_by_user_file",
}

func (h NotificationsHandler) GetNotifications(ctx context.Context, request *notifications.Empty) (*notifications.NotificationsResponse, error) {

	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "")
	}
	md_vals := md.Get("session_token")
	if len(md_vals) == 0 {
		return nil, status.Error(codes.Unauthenticated, "")
	}

	pkHex, err := hex.DecodeString(h.cfg.JWT_PUBLIC_KEY)
	if err != nil {
		return nil, err
	}
	pk, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pkHex)
	if err != nil {
		return nil, err
	}

	session_token, err := jwt.Parse(
		md_vals[0],
		func(t *jwt.Token) (any, error) { return pk, nil },
		jwt.WithValidMethods([]string{"ES256"}), // P-256 means ES256
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return nil, err
	}
	user := session_token.Claims.(jwt.MapClaims)

	notifsRaw, err := h.repo.Query("SELECT * FROM notifications_by_user WHERE user_id = ? LIMIT 50;", user["id"]).Iter().SliceMap()
	if err != nil {
		return nil, err
	}
	notifs := []*notifications.Notification{}
	for _, notif := range notifsRaw {
		n := &notifications.Notification{
			UserId:     notif["user_id"].(string),
			NotifiedAt: timestamppb.New(notif["notified_at"].(gocql.UUID).Time()),
			Type:       notif["n_type"].(string),
			ByUserId:   notif["by_user_id"].(string),
			ByUserName: notif["by_user_name"].(string),
			FType:      notif["f_type"].(string),
			FId:        notif["f_id"].(string),
			FName:      notif["f_name"].(string),
		}
		if v, ok := notif["added_f_id"].(string); ok {
			n.AddedFId = v
		}
		if v, ok := notif["added_f_name"].(string); ok {
			n.AddedFName = v
		}
		notifs = append(notifs, n)
	}
	return &notifications.NotificationsResponse{Notifications: notifs}, nil
}

func (h NotificationsHandler) InnerNotify(ctx context.Context, request *notifications.NotifyRequest) (*notifications.Empty, error) {

	if request == nil {
		return nil, status.Error(codes.InvalidArgument, "Invalid request")
	}

	if strings.TrimSpace(request.UserId) == "" {
		return nil, status.Error(codes.InvalidArgument, "Missing recipient")
	}
	if strings.TrimSpace(request.ByUserId) == "" || strings.TrimSpace(request.ByUserName) == "" {
		return nil, status.Error(codes.InvalidArgument, "Missing sender")
	}
	if strings.TrimSpace(request.FId) == "" || strings.TrimSpace(request.FName) == "" {
		return nil, status.Error(codes.InvalidArgument, "Missing file or folder")
	}
	if request.FType != "file" && request.FType != "folder" {
		return nil, status.Error(codes.InvalidArgument, "Invalid item type")
	}

	switch request.Type {
	case "shared", "updated":
		if request.AddedFId != "" || request.AddedFName != "" {
			return nil, status.Error(codes.InvalidArgument, "Unexpected added item")
		}
	case "added":
		if strings.TrimSpace(request.AddedFId) == "" || strings.TrimSpace(request.AddedFName) == "" {
			return nil, status.Error(codes.InvalidArgument, "Missing added item")
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "Invalid notification type")
	}

	notified_at := gocql.TimeUUID()
	b := h.repo.NewBatch(gocql.LoggedBatch)

	for _, table := range tables {
		b.Query(`INSERT INTO `+table+` (user_id, notified_at, n_type, by_user_id, by_user_name, f_type, f_id, f_name, added_f_id, added_f_name)
                VALUES (?,?,?,?,?,?,?,?,?,?)`,
			request.UserId, notified_at, request.Type, request.ByUserId, request.ByUserName,
			request.FType, request.FId, request.FName, request.AddedFId, request.AddedFName)
	}

	err := h.repo.ExecuteBatch(b)
	if err != nil {
		switch {
		case errors.Is(err, gocql.ErrNoConnections),
			errors.Is(err, gocql.ErrUnavailable),
			errors.Is(err, gocql.ErrTimeoutNoResponse):
			return nil, status.Error(codes.Unavailable, "Service busy, please try again")
		default:
			return nil, err // status.Error(codes.Internal, "Something went wrong")
		}
	}
	return &notifications.Empty{}, nil
}

// SELECT * FROM notifications_by_user       WHERE user_id = ? LIMIT 50;
// SELECT * FROM notifications_by_user_type  WHERE user_id = ? AND type = 'shared' LIMIT 50;
// SELECT * FROM notifications_by_user_actor WHERE user_id = ? AND by_user_id = ? LIMIT 50;
// SELECT * FROM notifications_by_user_file  WHERE user_id = ? AND f_id = ? LIMIT 50;

// -- pagination: add AND notified_at < ?  (or use PageState)
