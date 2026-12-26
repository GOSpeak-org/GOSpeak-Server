package shared

import (
	"errors"
	"io"

	"GOSpeak/internal/pkg"

	"github.com/gin-gonic/gin"
)

// InvalidBodyMsg 是 JSON 绑定失败统一返回的固定文案。
// 不把 binding/encoding 的错误原文回传：原文会带 Go 结构体字段名与 tag 名
// （例如 Key: 'PresignUploadRequest.Category' Error:Field validation ...），
// 属于实现细节泄露，对外只给固定文案。
const InvalidBodyMsg = "invalid request body"

// BindJSON 绑定「必需」的 JSON body：畸形 / 类型不匹配统一返回 INVALID_PARAMS。
// 返回 false 时已写入错误响应，调用方直接 return 即可。
func BindJSON(c *gin.Context, obj interface{}) bool {
	if err := c.ShouldBindJSON(obj); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, InvalidBodyMsg)
		return false
	}
	return true
}

// BindOptionalJSON 绑定「可省略」的 JSON body：空 body 允许（沿用调用方默认值），
// 畸形 JSON / 类型不匹配必须返回 INVALID_PARAMS 并中止。
// 旧实现直接 _ = c.ShouldBindJSON(&req) 丢弃错误，客户端发坏 JSON 会被静默
// 当成空请求（分页参数被悄悄重置为默认值），也可能把 binding 错误原文回传。
func BindOptionalJSON(c *gin.Context, obj interface{}) bool {
	if err := c.ShouldBindJSON(obj); err != nil {
		if errors.Is(err, io.EOF) {
			// 空 body：gin/encoding/json 以 io.EOF 表示，保留默认值语义。
			return true
		}
		pkg.Fail(c, pkg.INVALID_PARAMS, InvalidBodyMsg)
		return false
	}
	return true
}
