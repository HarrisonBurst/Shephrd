import { createAssistantMessageEventStream } from "@earendil-works/pi-ai";
import { appendFileSync, existsSync } from "node:fs";

export default function(pi) {
  if (process.env.WORKFLOW === "interrupted") {
    async function queue(ctx, phase) {
      appendFileSync(phase, "ready");
      while (!ctx.hasPendingMessages()) await new Promise(resolve => setTimeout(resolve, 25));
    }
    pi.on("tool_call", (event, ctx) => {
      if (event.toolCallId === "first") return queue(ctx, "before");
    });
    pi.on("tool_result", (event, ctx) => {
      if (event.toolCallId === "second") return queue(ctx, "after");
    });
  }
  const cost = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 };
  pi.registerProvider("fixture", {
    api: "offline", baseUrl: "offline", apiKey: "offline",
    models: [{ id: "local", name: "Local", input: ["text"], reasoning: false, cost, contextWindow: 128000, maxTokens: 1024 }],
    streamSimple(model, context) {
      const stream = createAssistantMessageEventStream();
      const input = JSON.stringify(context.messages);
      if ('SHEPHRD_MAIN_TOKEN' in process.env) throw Error('unexpected token');
      const review = input.includes('Private advisory review only');
      appendFileSync(process.env.HOME + (review ? '/private' : '/calls'), input + "\n");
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
      if (review) {
        if (context.tools?.length || !input.includes('three timeouts') || !input.includes('Trace is optional')) throw Error('unexpected review');
        message.content[0].text = '["partial","IndependentLogCount"]';
      } else if (request.includes("Shephrd persistent main turn")) {
        if (!input.includes("DelegatePair")) throw Error("missing conversation");
        const first = request.includes("QuartzPassed");
        if (!first && !request.includes("AmberVerified")) throw Error("missing full report");
        message.stopReason = "toolUse";
        const command = first ? "shephrd inbox ack 1" : "shephrd inbox ack 2";
        message.content = [{ type: "toolCall", id: first ? "first" : "second", name: "bash", arguments: { command } }];
      } else if (last.toolCallId === "first" || last.toolCallId === "second") {
        message.content[0].text = last.toolCallId === "first" ? "Started verification." : "Verification passed.";
      } else if (request.includes('DelegateThree')) {
        message.stopReason = 'toolUse';
        const command = "set -e; for n in 1 2 3; do shephrd task create --role driver --repo api --objective Investigate$n --acceptance 'Count timeouts. Trace is optional.'; shephrd task start t_$n; done";
        message.content = [{ type: 'toolCall', id: 'three', name: 'bash', arguments: { command } }];
      } else if (request.includes("DelegatePair") || request.includes("What happened")) {
        const command = request.includes("DelegatePair")
          ? "set -e; for n in 1 2; do shephrd task create --role driver --repo api --objective Review$n; shephrd task start t_$n; done"
          : "shephrd task list && shephrd task show t_1 && shephrd inbox && shephrd main decisions";
        message.stopReason = "toolUse";
        message.content = [{ type: "toolCall", id: request.includes("DelegatePair") ? "create" : "read", name: "bash", arguments: { command } }];
      } else if (last.toolCallId === "create" || request.includes('KeepChatting')) {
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
