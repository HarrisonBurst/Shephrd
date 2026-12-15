import {createAssistantMessageEventStream} from '@earendil-works/pi-ai';
import {appendFileSync} from 'node:fs';
export default function(pi) {
 const log = value => appendFileSync(process.env.HOME+'/calls', JSON.stringify(value)+'\n');
 const cost={input:0,output:0,cacheRead:0,cacheWrite:0};
 pi.registerProvider('fixture',{api:'fixture-offline',baseUrl:'offline',apiKey:'offline',models:['daily','other'].map(id=>({id,name:id,reasoning:true,input:['text'],cost,contextWindow:128000,maxTokens:1024})),streamSimple(model,ctx,opts){
   const stream=createAssistantMessageEventStream();
   const privateCall=!ctx.tools?.length;
   const input=JSON.stringify(ctx.messages);
   log({model:model.id,thinking:opts.reasoning,privateCall,input});
   let text='Foreground ready';
   if(privateCall){
     const data=JSON.parse(ctx.messages.at(-1).content);
     text=JSON.stringify(data.question.includes('cost') || input.includes('Stop latency') || input.includes('Change the goal') || input.includes('No estimates anywhere') ? ['surface','Need direction'] : ['advice',!data.instruction && input.includes('Three gaps') ? 'Exclude gaps from the median and report the three missing samples' : input.includes('Compare windows') ? 'Use timestamps to distinguish windows' : 'Compare observed samples']);
   }
   const message={role:'assistant',content:[{type:'text',text}],api:model.api,provider:model.provider,model:model.id,stopReason:'stop',timestamp:Date.now(),usage:{...cost,totalTokens:0,cost:{...cost,total:0}}};
   setTimeout(()=>{stream.push({type:'start',partial:message});stream.push({type:'done',reason:'stop',message});stream.end()},privateCall?700:100);return stream;
 }});
 pi.on('session_start',(_,ctx)=>log({ready:ctx.model?.id}));
 pi.on('agent_settled',async (_,ctx)=>{
   await pi.setModel(ctx.modelRegistry.find('fixture','other'));
   pi.setThinkingLevel('high');
   log({settled:true});
 });
}
