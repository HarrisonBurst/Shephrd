import { writeSync } from "node:fs";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export default function (pi: ExtensionAPI) {
	const fd = Number(process.env.SHEPHRD_PI_SETTLEMENT_FD);
	if (!process.env.SHEPHRD_RUN_TOKEN || !Number.isSafeInteger(fd) || fd < 3) return;

	let signaled = false;
	pi.on("agent_settled", (event, ctx) => {
		if (signaled || event.aborted) return;
		writeSync(fd, "S");
		signaled = true;
		ctx.shutdown();
	});
}
