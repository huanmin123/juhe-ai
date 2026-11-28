package gatewaypreauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// Port of request/error-response.ts: the known-error handler shared by the
// gateway routes. Branch order, status codes, payloads and the audit
// finalize inputs mirror the Node source。（agent guidance 渲染链已随 Chat-only
// Responses bridge 退役整链删除，待办 T176。）

// KnownErrorResponseInput mirrors HandleGatewayRequestKnownErrorResponseInput.
type KnownErrorResponseInput struct {
	Req          *GatewayRequest
	Res          GatewayResponseWriter
	AuditCapture AuditCaptureContext
	Err          error
	// Signal mirrors the request abort signal.
	Signal context.Context
}

// HandleGatewayRequestKnownErrorResponse mirrors
// handleGatewayRequestKnownErrorResponse; handled=false means the error is
// unknown and the caller keeps its generic failure path.
func (s *Service) HandleGatewayRequestKnownErrorResponse(input KnownErrorResponseInput) bool {
	req, res, auditCapture, err := input.Req, input.Res, input.AuditCapture, input.Err
	aborted := input.Signal != nil && input.Signal.Err() != nil
	abortSource, hasAbortSource := GatewayRequestAbortSourceOf(req)

	if aborted && hasAbortSource && abortSource == AbortSourceServerDiagnosticTimeout {
		statusCode := http.StatusGatewayTimeout
		responsePayload := GatewayErrorPayloadOf("服务端账户诊断超时", "gateway_timeout", "server_diagnostic_timeout")
		protocol := s.clientErrorProtocolOrOpenAI(req)
		clientPayload := GatewayErrorPayloadForProtocol(responsePayload, protocol)
		SendGatewayErrorResponse(res, statusCode, responsePayload, SendGatewayErrorResponseOptions{Protocol: protocol})
		auditCapture.Finalize(AuditFinalizeInput{
			Outcome:          AuditOutcomeGatewayFailed,
			Success:          false,
			StatusCode:       statusCode,
			ResponseHeaders:  responseHeadersToObject(res),
			ResponseBody:     marshalClientPayload(clientPayload),
			ResponsePartType: AuditPartGatewayError,
			ErrorPhase:       "server_diagnostic",
			ErrorCode:        "server_diagnostic_timeout",
			ErrorMessage:     responsePayload.Error.Message,
		})
		return true
	}

	if aborted && hasAbortSource && abortSource == AbortSourceServerDiagnosticCancel {
		statusCode := http.StatusInternalServerError
		responsePayload := GatewayErrorPayloadOf("服务端账户诊断已取消", "gateway_cancelled", "server_diagnostic_cancelled")
		protocol := s.clientErrorProtocolOrOpenAI(req)
		clientPayload := GatewayErrorPayloadForProtocol(responsePayload, protocol)
		SendGatewayErrorResponse(res, statusCode, responsePayload, SendGatewayErrorResponseOptions{Protocol: protocol})
		auditCapture.Finalize(AuditFinalizeInput{
			Outcome:          AuditOutcomeGatewayFailed,
			Success:          false,
			StatusCode:       statusCode,
			ResponseHeaders:  responseHeadersToObject(res),
			ResponseBody:     marshalClientPayload(clientPayload),
			ResponsePartType: AuditPartGatewayError,
			ErrorPhase:       "server_diagnostic",
			ErrorCode:        "server_diagnostic_cancelled",
			ErrorMessage:     responsePayload.Error.Message,
		})
		return true
	}

	if IsUpstreamRequestAbortedError(err) || aborted {
		auditCapture.Finalize(AuditFinalizeInput{
			Outcome:         "downstream_closed",
			Success:         false,
			StatusCode:      res.StatusCode(),
			ResponseHeaders: responseHeadersToObject(res),
			ErrorPhase:      "downstream",
			ErrorCode:       "downstream_connection_closed",
			ErrorMessage:    downstreamConnectionClosedMessage,
		})
		if tracking, ok := res.(*TrackingWriter); ok {
			if !tracking.WritableEnded() && !tracking.destroyed {
				tracking.End()
			}
		}
		return true
	}

	if localResponse, ok := asLocalProtocolResponse(err); ok {
		res.WriteHeader(localResponse.StatusCode)
		res.Header().Set("Content-Type", localResponse.ContentType)
		if strings.HasPrefix(localResponse.ContentType, "text/event-stream") {
			res.Header().Set("Cache-Control", "no-cache")
		}
		_, _ = res.Write([]byte(localResponse.Body))
		if tracking, ok := res.(*TrackingWriter); ok {
			tracking.End()
		}
		auditCapture.Finalize(AuditFinalizeInput{
			Outcome:          AuditOutcomeSuccess,
			Success:          true,
			StatusCode:       localResponse.StatusCode,
			ResponseHeaders:  responseHeadersToObject(res),
			ResponseBody:     localResponse.Body,
			ResponsePartType: AuditPartGatewayResponse,
			ErrorPhase:       "request_validation",
			ErrorCode:        localResponse.Code,
			ErrorMessage:     localResponse.Message,
		})
		return true
	}

	if validation, ok := asValidationOrCodexAdapterError(err); ok {
		statusCode := validation.StatusCode
		responsePayload := GatewayErrorPayloadOf(validation.Message, validation.Type, validation.Code)
		protocol := s.clientErrorProtocolOrOpenAI(req)
		clientPayload := GatewayErrorPayloadForProtocol(responsePayload, protocol)
		SendGatewayErrorResponse(res, statusCode, responsePayload, SendGatewayErrorResponseOptions{Protocol: protocol})
		auditCapture.Finalize(AuditFinalizeInput{
			Outcome:          AuditOutcomeGatewayFailed,
			Success:          false,
			StatusCode:       statusCode,
			ResponseHeaders:  responseHeadersToObject(res),
			ResponseBody:     marshalClientPayload(clientPayload),
			ResponsePartType: AuditPartGatewayError,
			ErrorPhase:       "request_validation",
			ErrorCode:        validation.Code,
			ErrorMessage:     validation.Message,
		})
		return true
	}

	return false
}

// CodexAdapterValidationError mirrors the consumed shape of
// OpenAIOAuthCodexAdapterError (G15 adapter): the fields the error renderer
// reads. The concrete adapter error implements CodexAdapterErrorMarker.
type CodexAdapterValidationError struct {
	Message    string
	Code       string
	StatusCode int
	Type       string
}

// CodexAdapterErrorMarker marks the codex OAuth adapter error type.
type CodexAdapterErrorMarker interface {
	error
	CodexAdapterError() *CodexAdapterValidationError
}

func asValidationOrCodexAdapterError(err error) (*CodexAdapterValidationError, bool) {
	if err == nil {
		return nil, false
	}
	var adapter CodexAdapterErrorMarker
	if errors.As(err, &adapter) {
		if payload := adapter.CodexAdapterError(); payload != nil {
			return payload, true
		}
	}
	var validation *GatewayRequestValidationError
	if errors.As(err, &validation) {
		return &CodexAdapterValidationError{
			Message:    validation.Message,
			Code:       validation.Code,
			StatusCode: validation.StatusCode,
			Type:       validation.Type,
		}, true
	}
	return nil, false
}

func asLocalProtocolResponse(err error) (*GatewayLocalProtocolResponse, bool) {
	var local *GatewayLocalProtocolResponse
	if errors.As(err, &local) {
		return local, true
	}
	return nil, false
}

// marshalClientPayload mirrors JSON.stringify(clientPayload).
func marshalClientPayload(payload any) string {
	encoded, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return ""
	}
	return string(encoded)
}

// responseHeadersToObject mirrors responseHeadersToObject(res) for the
// headers set so far.
func responseHeadersToObject(res GatewayResponseWriter) map[string]any {
	headers := map[string]any{}
	for name, values := range res.Header() {
		if len(values) == 1 {
			headers[name] = values[0]
			continue
		}
		list := make([]any, len(values))
		for i, value := range values {
			list[i] = value
		}
		headers[name] = list
	}
	return headers
}
