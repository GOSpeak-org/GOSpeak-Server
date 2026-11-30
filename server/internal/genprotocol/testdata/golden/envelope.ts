// GENERATED — 手改无效，跑 go run ./cmd/gen-protocol -out <dir>
import type {
	AckError,
	MessageDTO,
	RoomAckError,
	RoomJoinAck,
	RoomJoinSFUAck,
} from "./payloads";

// ACK 信封约定（与 ws.ACK 对应）：成功 data 携带结果，失败按事件的 errorIn 走两条通道。
// emitAck 成功路径 resolve 的是 data 本身（非信封）。
export interface AckFrame<T = unknown> {
	id?: string;
	event: string;
	data?: T;
	error?: { code: number; message: string };
}

// ACK 成功结果（来源 internal/protocol Catalog 的 AckData）。
// 服务端把 handler 返回的 JSON 文本放进 ACK.data（wire 上是字符串），
// 客户端 emitAck 解析后得到这里的类型；undefined 表示成功 ACK 无业务 data。
export interface AckDataMap {
	"message:delete": undefined;
	"message:edit": undefined;
	"message:react": undefined;
	"message:send": undefined;
	"message:unreact": undefined;
	"private:send": MessageDTO;
	"room:join": RoomJoinAck;
	"room:join:sfu": RoomJoinSFUAck;
	"room:leave": string;
}

export type AckEventName = keyof AckDataMap;

// AckResult<E>：emitAck 成功 resolve 的值（具体类型，不再是 unknown）。
export type AckResult<E extends AckEventName = AckEventName> = AckDataMap[E];

// ACK 失败载荷（来源 Catalog 的 AckError）：
// errorIn = "data" 时为 data.error（room 族，无错误码）；
// errorIn = "error" 时为帧级 ACK.error（{code, message}）。
export interface AckFailureMap {
	"message:delete": AckError;
	"message:edit": AckError;
	"message:react": AckError;
	"message:send": AckError;
	"message:unreact": AckError;
	"private:send": AckError;
	"room:join": RoomAckError;
	"room:join:sfu": RoomAckError;
	"room:leave": RoomAckError;
}

export type AckFailure<E extends AckEventName = AckEventName> =
	AckFailureMap[E];

// 失败载荷所在通道，与 AckFailureMap 一一对应。
export const ACK_ERROR_IN = {
	"message:delete": "error",
	"message:edit": "error",
	"message:react": "error",
	"message:send": "error",
	"message:unreact": "error",
	"private:send": "error",
	"room:join": "data",
	"room:join:sfu": "data",
	"room:leave": "data",
} as const satisfies Record<AckEventName, "data" | "error">;

export type AckErrorIn<E extends AckEventName = AckEventName> =
	(typeof ACK_ERROR_IN)[E];

// AckWireData<E>：wire 上 ACK.data 的完整类型——成功结果，或 data 通道的失败载荷
// （仅 errorIn = "data" 的事件并入失败载荷；"error" 通道的失败不进 data）。
export type AckWireData<E extends AckEventName = AckEventName> =
	(typeof ACK_ERROR_IN)[E] extends "data"
		? AckResult<E> | AckFailure<E>
		: AckResult<E>;

// AckPayload<T>：emitAck 成功路径 resolve 的 data 类型（保留原有语义）。
export type AckPayload<T> = T;
