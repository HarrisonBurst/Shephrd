import { createAssistantMessageEventStream } from "@earendil-works/pi-ai";
import { appendFileSync, existsSync } from "node:fs";

export default function(pi) {
  const cost = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 };
  pi.registerProvider("fixture", {
    api: "offline", baseUrl: "offline", apiKey: "offline",
    models: [{ id: "local", name: "Local", input: ["text"], reasoning: false, cost, contextWindow: 128000, maxTokens: 1024 }],
    streamSimple(model, context) {
      const stream = createAssistantMessageEventStream();
      const input = JSON.stringify(context.messages);
      appendFileSync("calls", input + "\n");
      const last = context.messages.at(-1);
      const request = last.role === "user" ? JSON.stringify(last.content) : "";
      const message = {
        role: "assistant", api: model.api, provider: model.provider, model: model.id,
        timestamp: Date.now(), usage: { ...cost, totalTokens: 0, cost: { ...cost, total: 0 } },
        stopReason: "stop", content: [{ type: "text", text: "Retrieved" }],
      };
      function done() {
        stream.push({ type: "done", reason: message.stopReason, message });
        stream.end();
      }
      if (request.includes("DelegatePair") || request.includes("What happened")) {
        const command = request.includes("DelegatePair")
          ? "set -e; for n in 1 2; do shephrd task create --role driver --repo api --objective Review$n; shephrd task start t_$n; done"
          : "shephrd task list && shephrd task show t_1 && shephrd inbox";
        message.stopReason = "toolUse";
        message.content = [{ type: "toolCall", id: request.includes("DelegatePair") ? "create" : "read", name: "bash", arguments: { command } }];
      } else if (last.toolCallId === "create") {
        message.content[0].text = "StreamingStart";
        stream.push({ type: "start", partial: message });
        stream.push({ type: "text_start", contentIndex: 0, partial: message });
        stream.push({ type: "text_delta", contentIndex: 0, delta: "StreamingStart", partial: message });
        const timer = setInterval(() => {
          if (!existsSync("finish")) return;
          clearInterval(timer);
          message.content[0].text += " StreamingEnd";
          stream.push({ type: "text_delta", contentIndex: 0, delta: " StreamingEnd", partial: message });
          done();
        }, 25);
        return stream;
      }
      setTimeout(done, 0);
      return stream;
    },
  });
}
