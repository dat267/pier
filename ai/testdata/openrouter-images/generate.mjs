// Regenerate: node --experimental-strip-types ai/testdata/openrouter-images/generate.mjs ./pi > ai/testdata/openrouter-images/golden.json
import {registerHooks} from "node:module";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";
const root=resolve(process.argv[2]);
registerHooks({resolve(s,c,next){return s==="@earendil-works/pi-telemetry"?{url:pathToFileURL(resolve(root,"packages/telemetry/src/index.ts")).href,shortCircuit:true}:next(s,c);}});
const {generateImages}=await import(pathToFileURL(resolve(root,"packages/ai/src/images.ts")));

const imageModel=(overrides={})=>({
	type:"image", id:"google/gemini-2.5-flash-image", name:"Gemini Image",
	api:"openrouter-images", provider:"openrouter", baseUrl:"https://invalid.test/api/v1",
	input:["text","image"], output:["image","text"],
	cost:{input:0,output:0,cacheRead:0,cacheWrite:0},
	...overrides,
});
const chatModel=(overrides={})=>({
	type:"image", id:"google/gemini-3.1-flash-image-preview", name:"Gemini 3.1 Flash Image Preview",
	api:"openrouter-chat-images", provider:"openrouter", baseUrl:"https://invalid.test/api/v1",
	input:["text","image"], output:["text","image"],
	cost:{input:0.015,output:0.03,cacheRead:0,cacheWrite:0},
	headers:{"HTTP-Referer":"https://example.com"},
	...overrides,
});
const text=(t)=>({type:"text",text:t});
const img=(data="QUJD",mimeType="image/png")=>({type:"image",data,mimeType});
const defaultContext={input:[text("a cat"),img()]};

const imagesDefault={
	created:1790885807,
	data:[{b64_json:"ZmFrZS1wbmc=",media_type:"image/png"}],
	usage:{prompt_tokens:12,completion_tokens:4175,total_tokens:4187,cost:0.041},
};
const chatDefault={
	id:"img-1",
	usage:{prompt_tokens:12,completion_tokens:34,prompt_tokens_details:{cached_tokens:0}},
	choices:[{finish_reason:"stop",message:{content:"Here is your image.",images:[{image_url:"data:image/png;base64,ZmFrZS1wbmc="}]}}],
};

const cases=[
	// openrouter-images: POST /api/v1/images
	{name:"images-default",model:imageModel(),context:defaultContext,response:imagesDefault},
	{name:"images-multi-image",model:imageModel(),context:{input:[text("two pictures"),img("QUJD","image/png"),img("REVG","image/jpeg")]},
		options:{aspectRatio:"16:9",size:"2K"},response:imagesDefault},
	{name:"images-text-only",model:imageModel(),context:{input:[text("no picture")]},response:imagesDefault},
	{name:"images-image-only",model:imageModel(),context:{input:[img()]},response:imagesDefault,noRequest:true},
	{name:"images-unicode-text",model:imageModel(),context:{input:[text("emoji 😀🚀 astral 𝒜 cjk 日本語 \"quoted\" \\backslash\nsecond line"),img()]},response:imagesDefault},
	{name:"images-payload-replacement",model:imageModel(),context:defaultContext,
		replacement:{model:"replacement",prompt:"changed",response_format:"b64_json",z:1,a:2},response:imagesDefault},
	{name:"images-auth-error",model:imageModel(),context:{input:[text("a cat")]},fail:{status:401,body:'{"error":{"message":"no key"}}'}},
	{name:"images-text-error",model:imageModel(),context:{input:[text("a cat")]},fail:{status:403,body:"nope"}},
	{name:"images-empty-error",model:imageModel(),context:{input:[text("a car")]},fail:{status:400,body:""}},
	{name:"images-retry-header",model:imageModel(),context:{input:[text("a cat")]},options:{maxRetries:1},
		fail:{status:500,body:'{"error":{"message":"busy"}}',headers:{"retry-after-ms":"0"}}},
	{name:"images-empty-data",model:imageModel(),context:{input:[text("a cat")]},response:{data:[]}},
	{name:"images-data-url",model:imageModel(),context:{input:[text("a cat")]},
		response:{data:[{b64_json:"data:image/webp;base64,QUJD"}]}},
	{name:"images-media-type-trimmed",model:imageModel(),context:{input:[text("a cat")]},
		response:{data:[{b64_json:"QUJD",media_type:"  image/jpeg  "}]}},
	{name:"images-missing-media-type",model:imageModel(),context:{input:[text("a cat")]},
		response:{data:[{b64_json:"ZmFrZS1wbmc=",media_type:"image/png"},{b64_json:"ZmFrZS1wbmc="}]}},
	{name:"images-blank-media-type",model:imageModel(),context:{input:[text("a cat")]},
		response:{data:[{b64_json:"QUJD",media_type:"   "}]}},
	{name:"images-non-image-items",model:imageModel(),context:{input:[text("a cat")]},
		response:{data:[null,{b64_json:""},{b64_json:5},{b64_json:"QUJD",media_type:"image/png"}]}},
	{name:"images-response-error",model:imageModel(),context:{input:[text("a cat")]},
		response:{error:{message:"  Resolution not supported  "}}},
	{name:"images-response-error-code",model:imageModel(),context:{input:[text("a cat")]},
		response:{error:{code:503,message:"   "}}},
	{name:"images-unexpected-response",model:imageModel(),context:{input:[text("a cat")]},response:[1,2]},
	{name:"images-usage-byok",model:imageModel({cost:{input:1,output:2,cacheRead:0.5,cacheWrite:3,imageOutput:10}}),context:{input:[text("a cat")]},
		response:{data:[{b64_json:"QUJD",media_type:"image/png"}],usage:{
			prompt_tokens:100,completion_tokens:50,prompt_tokens_details:{cached_tokens:30,cache_write_tokens:10},
			completion_tokens_details:{reasoning_tokens:5,image_tokens:40},
			total_tokens:190,cost:0.25,is_byok:true,
			cost_details:{upstream_inference_cost:0.1,upstream_inference_prompt_cost:0.04,upstream_inference_completions_cost:0.06},
		}}},
	{name:"images-usage-report-cost",model:imageModel(),context:{input:[text("a cat")]},
		response:{data:[{b64_json:"QUJD",media_type:"image/png"}],usage:{
			prompt_tokens:12,completion_tokens:4175,total_tokens:4187,cost:0.041,is_byok:false,
		}}},
	{name:"images-usage-negative",model:imageModel(),context:{input:[text("a cat")]},
		response:{data:[{b64_json:"QUJD",media_type:"image/png"}],usage:{
			prompt_tokens:10,completion_tokens:-4,prompt_tokens_details:{cached_tokens:-2,cache_write_tokens:-3},
			completion_tokens_details:{reasoning_tokens:-1,image_tokens:-5},total_tokens:20,
		}}},
	{name:"images-ignores-response-id",model:imageModel(),context:{input:[text("a cat")]},
		response:{id:"resp-1",data:[{b64_json:"QUJD",media_type:"image/png"}]}},
	{name:"images-usage-null",model:imageModel(),context:{input:[text("a cat")]},
		response:{data:[{b64_json:"QUJD",media_type:"image/png"}],usage:null}},
	{name:"images-usage-malformed",model:imageModel(),context:{input:[text("a cat")]},
		response:{data:[{b64_json:"QUJD",media_type:"image/png"}],usage:{
			prompt_tokens:"12",completion_tokens:true,prompt_tokens_details:"x",
			completion_tokens_details:{reasoning_tokens:"5",image_tokens:-5},
			total_tokens:"20",is_byok:"yes",cost:0.5,
		}}},
	{name:"images-no-retry-default",model:imageModel(),context:{input:[text("a cat")]},
		fail:{status:500,body:'{"error":{"message":"busy"}}',headers:{"retry-after-ms":"0"}}},

	// openrouter-chat-images: POST /api/v1/chat/completions
	{name:"chat-default",model:chatModel(),context:{input:[text("Generate a dog")]},response:chatDefault},
	{name:"chat-image-only-output",model:chatModel({output:["image"],id:"black-forest-labs/flux.2-pro",name:"FLUX.2 Pro"}),context:{input:[text("Generate a dog")]},
		response:{id:"img-2",choices:[{finish_reason:"stop",message:{content:null,images:[{image_url:"data:image/png;base64,ZmFrZS1wbmc="}]}}]}},
	{name:"chat-image-config",model:chatModel(),context:{input:[text("A landscape")]},options:{aspectRatio:"16:9",size:"2K"},response:chatDefault},
	{name:"chat-image-input",model:chatModel(),context:{input:[text("make blue"),img("QUJD","image/jpeg")]},response:chatDefault},
	{name:"chat-payload-replacement",model:chatModel(),context:{input:[text("Generate a dog")]},
		replacement:{model:"replacement",messages:[{role:"user",content:"changed"}],stream:false,modalities:["image"],z:1,a:2},response:chatDefault},
	{name:"chat-finish-reason-error",model:chatModel({id:"openai/gpt-5-image",name:"GPT-5 Image",cost:{input:10,output:10,cacheRead:1.25,cacheWrite:0}}),
		context:{input:[text("A compass rose")]},
		response:{id:"gen-err-1",usage:{prompt_tokens:12,completion_tokens:556,cost:0,is_byok:false,cost_details:{upstream_inference_cost:0.00568,upstream_inference_prompt_cost:0.00012,upstream_inference_completions_cost:0.00556}},
			choices:[{finish_reason:"error",native_finish_reason:null,message:{role:"assistant",content:null}}]}},
	{name:"chat-native-finish-reason",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{id:"gen-native",choices:[{finish_reason:"error",native_finish_reason:"IMAGE_SAFETY",message:{role:"assistant",content:null}}]}},
	{name:"chat-finish-end",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{id:"gen-end",choices:[{finish_reason:"end",message:{content:"ok"}}]}},
	{name:"chat-no-choices",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{id:"gen-empty",error:{message:null,code:null},choices:[]}},
	{name:"chat-no-choices-with-error",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{id:"gen-empty-err",error:{message:"Top-level error",code:503},choices:[]}},
	{name:"chat-choice-error-falls-back",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{id:"gen-choice-err",error:{code:503,message:"Top-level error"},choices:[{finish_reason:"error",error:{message:"   ",code:""},message:{role:"assistant",content:null}}]}},
	{name:"chat-choice-error-code",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{choices:[{error:{code:429},message:{content:null}}]}},
	{name:"chat-choice-not-record",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{error:{message:"bad"},choices:[null]}},
	{name:"chat-http-error",model:chatModel(),context:{input:[text("A compass rose")]},fail:{status:401,body:'{"error":{"message":"no key"}}'}},
	{name:"chat-text-error",model:chatModel(),context:{input:[text("A compass rose")]},fail:{status:403,body:"nope"}},
	{name:"chat-empty-error",model:chatModel(),context:{input:[text("A compass rose")]},fail:{status:400,body:""}},
	{name:"chat-http-error-retry",model:chatModel(),context:{input:[text("A compass rose")]},options:{maxRetries:1},
		fail:{status:500,body:'{"error":{"message":"Upstream error"}}',headers:{"retry-after-ms":"0"}}},
	{name:"chat-unexpected-response",model:chatModel(),context:{input:[text("A compass rose")]},response:"nope"},
	{name:"chat-null-body",model:chatModel(),context:{input:[text("A compass rose")]},response:null},
	{name:"chat-usage-byok-false",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{id:"gen-ok-1",usage:{prompt_tokens:15,completion_tokens:1290,cost:0.042,is_byok:false,cost_details:null},
			choices:[{finish_reason:"stop",message:{content:null,images:[{image_url:"data:image/png;base64,ZmFrZS1wbmc="}]}}]}},
	{name:"chat-usage-reasoning-image-tokens",model:chatModel({id:"google/gemini-3-pro-image",name:"Gemini 3 Pro Image",cost:{input:2,output:12,imageOutput:120,cacheRead:0.2,cacheWrite:0.375}}),
		context:{input:[text("A compass rose")]},
		response:{id:"gen-reasoning-1",usage:{prompt_tokens:15,completion_tokens:2290,completion_tokens_details:{reasoning_tokens:1000,image_tokens:1120}},
			choices:[{finish_reason:"stop",message:{content:null,images:[{image_url:"data:image/png;base64,ZmFrZS1wbmc="}]}}]}},
	{name:"chat-image-object-url",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{id:"gen-obj",choices:[{finish_reason:"stop",message:{content:null,images:[{image_url:{url:"data:image/jpeg;base64,REVG"}},{image_url:"https://example.com/remote.png"},{"image_url":5},null]}}]}},
	{name:"chat-unicode-text",model:chatModel(),context:{input:[text("emoji 😀🚀 astral 𝒜 cjk 日本語 \"quoted\" \\backslash\nsecond line")]},response:chatDefault},
	{name:"chat-empty-id",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{id:"",choices:[{finish_reason:"stop",message:{content:"ok"}}]}},
	{name:"chat-non-string-id",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{id:123,choices:[{finish_reason:"stop",message:{content:"ok"}}]}},
	{name:"chat-usage-null",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{choices:[{finish_reason:"stop",message:{content:"ok"}}],usage:null}},
	{name:"chat-message-not-record",model:chatModel(),context:{input:[text("A compass rose")]},
		response:{choices:[{finish_reason:"stop",message:"oops"}]}},
	{name:"chat-no-retry-default",model:chatModel(),context:{input:[text("A compass rose")]},
		fail:{status:500,body:'{"error":{"message":"Upstream error"}}',headers:{"retry-after-ms":"0"}}},
];

const fixtures=[];
for(const input of cases){
	let body,path,attempts=0;
	globalThis.fetch=async(url,init)=>{
		attempts++;
		path=new URL(url).pathname;body=init.body;
		if(input.fail){
			const headers={"content-type":"application/json",...(input.fail.headers??{})};
			return new Response(input.fail.body,{status:input.fail.status,headers});
		}
		return new Response(JSON.stringify(input.response===undefined ? imagesDefault : input.response),{headers:{"content-type":"application/json"}});
	};
	const statuses=[];
	const options={apiKey:"token",onResponse:(response)=>{statuses.push(response.status);},...(input.options??{})};
	if(input.replacement)options.onPayload=()=>input.replacement;
	const context=input.context??defaultContext;
	const result=await generateImages(input.model,context,options);
	if(!input.noRequest&&!input.fail&&input.response===undefined&&result.stopReason!=="stop")throw Error(`${input.name}: ${result.errorMessage??"no request"}`);
	result.timestamp=1; // normalize so the golden regenerates byte-identically
	const fixture={name:input.name,model:input.model,input:context.input,path,body,attempts,statuses,result:JSON.stringify(result)};
	if(input.options)fixture.options=input.options;
	if(input.noRequest)fixture.noRequest=true;
	if(input.fail)fixture.fail=input.fail;
	if(input.response!==undefined)fixture.response=input.response;
	if(input.replacement)fixture.replacement=input.replacement;
	fixtures.push(fixture);
}
console.log(JSON.stringify(fixtures,null,2));
