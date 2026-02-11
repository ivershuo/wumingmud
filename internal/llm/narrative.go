package llm

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
)

// ExceptionTranslator 异常转叙事
// 将技术异常转化为江湖风格的描述

type ExceptionTranslator struct{}

// TranslateError 将技术异常转换为叙事文本
func (et *ExceptionTranslator) TranslateError(err error) string {
	return et.fallback(err)
}

// 异常类型转叙事
func (et *ExceptionTranslator) fallback(err error) string {
	return et.fallbackByType(err)
}

// fallbackByType 根据异常类型返回不同的江湖化描述
func (et *ExceptionTranslator) fallbackByType(err error) string {
	switch err.(type) {
	case *net.OpError:
		return "四周云雾缭绕，你暂时失去了方向。"

	case *os.PathError:
		return "山高路远，你迷失在山林深处..."

	case *json.UnmarshalTypeError:
		return "你的思绪有些混乱，无法理解..."

	case *RateLimitError:
		return "江湖气运不济，请稍后再试..."

	case *TimeoutError:
		return "对方若有所思，请耐心等待..."

	case *ErrorResponse:
		return "对方的想法令人难以揣测..."

	default:
		if err == context.DeadlineExceeded {
			return "天地元气动荡，你的神识开始模糊..."
		}
		if err == context.Canceled {
			return "你感觉被人暗中观察，行动变得迟缓..."
		}
		if err == sql.ErrNoRows {
			return "江湖传言变得扑朔迷离..."
		}
		if err == ErrRateLimit {
			return "江湖气运不济，请稍后再试..."
		}
		if err == ErrTimeout {
			return "对方若有所思，请耐心等待..."
		}
		return "天地突变，世界异常..."
	}
}

// Fallback 后备叙事
func (et *ExceptionTranslator) fallback2(err error) string {
	defaultNarrative := "天地异变，江湖中...（未知原因：{{err.Error()}})"

	return fmt.Sprintf("%s (%v)", defaultNarrative, err)
}
