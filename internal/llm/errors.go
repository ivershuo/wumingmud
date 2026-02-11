package llm

import "errors"

// 自定义错误类型
var (
	ErrRateLimit = errors.New("rate limit exceeded")
	ErrTimeout   = errors.New("request timeout")
	ErrResponse  = errors.New("error response from LLM")
)

// RateLimitError 速率限制错误
type RateLimitError struct {
	RetryAfter int
}

func (e *RateLimitError) Error() string {
	return "rate limit exceeded"
}

// TimeoutError 超时错误
type TimeoutError struct {
	Message string
}

func (e *TimeoutError) Error() string {
	return e.Message
}

// ErrorResponse LLM响应错误
type ErrorResponse struct {
	Code    string
	Message string
}

func (e *ErrorResponse) Error() string {
	return e.Message
}
