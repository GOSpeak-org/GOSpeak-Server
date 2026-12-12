import { describe, expect, it } from "vitest";
import { api, assertSuccess, registerUser } from "../helpers";

interface ServerVersionInfo {
	version: string;
	commit: string;
}

/**
 * 服务端更新端点对已登录用户开放：客户端「关于」页要展示当前连接的服务端
 * 版本，这是用户可见信息，不再要求 admin。这里锁定两个契约：
 *   1. 普通用户能读到当前版本（/current）；
 *   2. 未登录访问被拒（端点仍挂在 protected 组内）。
 * /check 依赖 GitHub 网络，这里不断言其结果，只验证权限不被误放开。
 */
describe("system update module", () => {
	it("已登录的普通用户可以读取当前服务端版本", async () => {
		const user = await registerUser("sysver");

		const result = await api<ServerVersionInfo>(
			"/api/v1/system/update/current",
			{ method: "GET", token: user.access_token },
		);

		const data = assertSuccess(result);
		expect(typeof data.version).toBe("string");
		expect(data.version.length).toBeGreaterThan(0);
	});

	it("未登录访问当前版本被拒绝", async () => {
		const result = await api("/api/v1/system/update/current", {
			method: "GET",
		});

		expect(result.status).not.toBe(200);
		expect(result.code).not.toBe(0);
	});
});
