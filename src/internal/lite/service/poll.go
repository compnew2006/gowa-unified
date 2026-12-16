package service

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	domainMessage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/message"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Poll create + vote (upstream v10.5 poll votes; poll create existed
// upstream as POST /send/poll but Lite never exposed either). Both
// routes ride the send family rules: tenancy 404 first, then the
// device grant (nil caller fails closed), then the inbox send policy
// — a poll is a message in the chat, a vote acts on one.

// cleanPollOptions trims options and rejects blanks/duplicates
// (upstream ValidateSendPoll uniqueness).
func cleanPollOptions(options []string) ([]string, error) {
	clean := make([]string, 0, len(options))
	seen := map[string]bool{}
	for _, o := range options {
		o = strings.TrimSpace(o)
		if o == "" {
			return nil, &ValidationError{Msg: "poll options must not be blank"}
		}
		if seen[o] {
			return nil, &ValidationError{Msg: "poll options must be unique"}
		}
		seen[o] = true
		clean = append(clean, o)
	}
	return clean, nil
}

// SendPoll creates a poll in one chat. Idempotency mirrors SendText:
// claim before dispatch, replay returns the stored result, unknown is
// terminal (never auto-resent). The question is cached as the sent
// message content so the chat list/timeline show it immediately.
func (s *SendService) SendPoll(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, question string, options []string, maxAnswer int, idempotencyKey string) (SendResult, error) {
	return s.sendPoll(ctx, caller, deviceID, chatJID, connectionID, question, options, maxAnswer, idempotencyKey, true)
}

// SendSystemPoll is SendPoll for system flows (close-rating poll):
// skips grant + inbox policy like SendSystemText, keeps tenancy,
// validation and idempotency. Unknown outcome signals
// ErrSendOutcomeUnknown so retry queues never double-prompt.
func (s *SendService) SendSystemPoll(ctx context.Context, userID int64, deviceID, chatJID, connectionID, question string, options []string, idempotencyKey string) (SendResult, error) {
	caller := &store.SessionUser{User: &store.User{ID: userID}}
	res, err := s.sendPoll(ctx, caller, deviceID, chatJID, connectionID, question, options, 1, idempotencyKey, false)
	if err == nil && res.Status == "unknown" {
		return res, ErrSendOutcomeUnknown
	}
	return res, err
}

func (s *SendService) sendPoll(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, question string, options []string, maxAnswer int, idempotencyKey string, enforce bool) (SendResult, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return SendResult{}, &ValidationError{Msg: "poll question is required"}
	}
	clean, err := cleanPollOptions(options)
	if err != nil {
		return SendResult{}, err
	}
	if len(clean) == 0 {
		return SendResult{}, &ValidationError{Msg: "poll options are required"}
	}
	if maxAnswer < 1 || maxAnswer > len(clean) {
		return SendResult{}, &ValidationError{Msg: "max_answer must be between 1 and the number of options"}
	}
	tenantID, target, err := s.resolveSendTarget(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return SendResult{}, err
	}
	if enforce {
		if err := assertDeviceGrant(caller, target.ConnectionID, target.StorageID); err != nil {
			return SendResult{}, err
		}
	}
	if caller == nil || caller.User == nil {
		return SendResult{}, &ValidationError{Msg: "caller is required"}
	}
	if enforce {
		if err := s.enforceSendPolicy(ctx, caller.User.ID, deviceID, chatJID, connectionID); err != nil {
			return SendResult{}, err
		}
	}
	key := normalizeIdempotencyKey(idempotencyKey)
	meta := store.IdempotencyMeta{UserID: caller.User.ID, DeviceID: deviceID, ChatJID: chatJID, ConnectionID: connectionID, Kind: "poll"}
	outcome, replay, err := s.st.ClaimIdempotencyKey(ctx, tenantID, key, meta)
	if err != nil {
		return SendResult{}, err
	}
	switch outcome {
	case store.ClaimReplay:
		res := SendResult{MessageID: replay.MessageID, Status: replay.Status, IdempotencyKey: key}
		if replay.Status == "sent" && replay.MessageID != "" {
			s.cacheSentText(ctx, tenantID, caller.User.ID, connectionID, deviceID, chatJID, replay.MessageID, question, "")
		}
		return res, nil
	case store.ClaimInProgress:
		return SendResult{}, ErrSendInProgress
	case store.ClaimConflict:
		return SendResult{}, ErrIdempotencyConflict
	}

	messageID, sendErr := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			resp, err := s.sender.SendPoll(sendCtx, domainSend.PollRequest{
				BaseRequest: domainSend.BaseRequest{Phone: chatJID},
				Question:    question,
				Options:     clean,
				MaxAnswer:   maxAnswer,
			})
			return resp.MessageID, err
		}
		var out struct {
			MessageID string `json:"message_id"`
			Status    string `json:"status"`
		}
		err := target.Client.FetchForDevice(ctx, http.MethodPost, "/send/poll", nil,
			map[string]any{"phone": chatJID, "question": question, "options": clean, "max_answer": maxAnswer},
			&out, target.GatewayID)
		return out.MessageID, err
	})
	if isSendOutcomeUnknown(sendErr) {
		s.completeIdempotency(ctx, tenantID, key, "unknown", nil)
		return SendResult{Status: "unknown", IdempotencyKey: key}, nil
	}
	if sendErr != nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, sendErr
	}
	s.completeIdempotency(ctx, tenantID, key, "sent",
		&store.IdempotencyResult{MessageID: messageID, Status: "sent"})
	s.cacheSentText(ctx, tenantID, caller.User.ID, connectionID, deviceID, chatJID, messageID, question, "")
	return SendResult{MessageID: messageID, Status: "sent", IdempotencyKey: key}, nil
}

// VotePoll votes in a poll message (upstream v10.5
// POST /message/:id/poll-vote). An empty options list retracts the
// vote (upstream validation allows it: NotNil + each-required).
// Blank entries are rejected. A revoked poll message cannot be
// voted on (reaction parity).
func (s *SendService) VotePoll(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, messageID string, options []string) (SendResult, error) {
	clean := make([]string, 0, len(options))
	for _, o := range options {
		o = strings.TrimSpace(o)
		if o == "" {
			return SendResult{}, &ValidationError{Msg: "poll vote options must not be blank"}
		}
		clean = append(clean, o)
	}
	tenantID, target, err := s.resolveSendTarget(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return SendResult{}, err
	}
	if err := assertDeviceGrant(caller, target.ConnectionID, target.StorageID); err != nil {
		return SendResult{}, err
	}
	if caller == nil || caller.User == nil {
		return SendResult{}, &ValidationError{Msg: "caller is required"}
	}
	if err := s.enforceSendPolicy(ctx, caller.User.ID, deviceID, chatJID, connectionID); err != nil {
		return SendResult{}, err
	}
	if cached, err := s.st.GetCachedMessage(ctx, tenantID, connectionID, deviceID, chatJID, messageID); err == nil && cached.IsRevoked {
		return SendResult{}, &ValidationError{Msg: "cannot vote in a revoked poll"}
	}
	if _, err := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			_, err = s.messenger.PollVote(sendCtx, domainMessage.PollVoteRequest{
				MessageID: messageID, Phone: chatJID, Options: clean,
			})
			return "", err
		}
		var out domainMessage.GenericResponse
		err := target.Client.FetchForDevice(ctx, http.MethodPost,
			"/message/"+url.PathEscape(messageID)+"/poll-vote", nil,
			map[string]any{"phone": chatJID, "options": clean}, &out, target.GatewayID)
		return "", err
	}); err != nil {
		return SendResult{}, err
	}
	return SendResult{MessageID: messageID, Status: "ok"}, nil
}
