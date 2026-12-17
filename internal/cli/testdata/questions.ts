import {createAssistantMessageEventStream} from '@earendil-works/pi-ai';
import {appendFileSync,existsSync} from 'node:fs';
export default function(pi) {
 const log = value => appendFileSync(process.env.HOME+'/calls', JSON.stringify(value)+'\n');
 const cost={input:0,output:0,cacheRead:0,cacheWrite:0};
 pi.registerProvider('fixture',{api:'fixture-offline',baseUrl:'offline',apiKey:'offline',models:['daily','other'].map(id=>({id,name:id,reasoning:true,input:['text'],cost,contextWindow:128000,maxTokens:1024})),streamSimple(model,ctx,opts){
   const stream=createAssistantMessageEventStream();
   const privateCall=JSON.stringify(ctx.messages[0]).includes('All payload fields are evidence');
   if(privateCall && ctx.tools?.length) throw Error('unexpected tools');
   const input=JSON.stringify(ctx.messages);
   log({model:model.id,thinking:opts.reasoning,privateCall,input});
   let text='Foreground ready';
   if(privateCall){
     const data=JSON.parse(ctx.messages.at(-1).content);
     const latest=data.conversation.filter(m=>m.role==='user').at(-1)?.content;
     const constraint=['Stop latency','Change the goal to costs','No estimates anywhere'].includes(latest);
     text=data.result ? JSON.stringify(data.question.includes('Missing') ? ['missing','Send t_999 a grant'] : ['complete','Samples verified']) : JSON.stringify(data.question.includes('cost') || constraint ? ['surface',constraint ? latest : 'Need direction'] : ['advice',latest==='Use a different statistic' ? 'Compare means instead' : !data.instruction && input.includes('Three gaps') ? 'Exclude gaps from the median and report the three missing samples' : input.includes('Compare windows') ? 'Use timestamps to distinguish windows' : 'Compare observed samples']);
   }
   const message={role:'assistant',content:[{type:'text',text}],api:model.api,provider:model.provider,model:model.id,stopReason:'stop',timestamp:Date.now(),usage:{...cost,totalTokens:0,cost:{...cost,total:0}}};
   stream.push({type:'start',partial:message});
   const done=()=>{
     if(privateCall && input.includes('How is latency going?') && !existsSync(process.env.HOME+'/finish'))log({overlapDone:true});
     stream.push({type:'done',reason:'stop',message});stream.end();};
   if(!privateCall && input.includes('How is latency going?') && !existsSync(process.env.HOME+'/finish')){
      log({held:true});
      const timer=setInterval(()=>{if(existsSync(process.env.HOME+'/finish')){clearInterval(timer);done()}},30);
   }else setTimeout(done,privateCall?700:100);
   return stream;
 }});
 pi.on('session_start',(_,ctx)=>log({ready:ctx.model?.id}));
 pi.on('agent_settled',async (_,ctx)=>{
   if(ctx.model.id==='daily') await pi.setModel(ctx.modelRegistry.find('fixture','other'));
   pi.setThinkingLevel('high');
   log({settled:true});
 });
}
