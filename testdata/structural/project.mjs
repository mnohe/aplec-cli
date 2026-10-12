// Regenerate safe structural workloads from LOCAL conversion reports.
// Usage: node project.mjs OUTPUT_DIR TASKCTL_JSON ITUR_JSON CVAI_JSON BRAID_JSON
// Only enums, cardinalities and references mapped to synthetic IDs survive.
import fs from "node:fs/promises";
import path from "node:path";
import {fileURLToPath} from "node:url";

export async function project(output,inputs){
const kinds=["taskctl","itur","cvai","braid"];
if(!output||inputs.length!==4)throw Error("Usage: node project.mjs OUTPUT_DIR TASKCTL_JSON ITUR_JSON CVAI_JSON BRAID_JSON");
const states=new Set(["planning","ready","ongoing","waiting","paused","done","cancelled"]);
const sourceStates=new Set(["planning","ready","ongoing","paused","done","cancelled","backlog","incomplete","completed","current","unlocated","backlog.available","backlog.deferred","current.awaiting_verification","history.completed"]);
const issueCodes=new Set(["incomplete-handoff","completion-verification","unlocated-detail","conflicting-lifecycle","verification-state","unknown-dependency","dependency-cycle","duplicate-task","duplicate-project","decision-mapping","manifest-membership","manifest-state","owner-mismatch","front-matter","missing-task-file","source-protocol","dependency-syntax"]);
const verification=new Set(["pending","passed","failed","skipped","unavailable"]);
const classes=[
 ["unknown dependency:","unknown-dependency"],["dependency cycle","dependency-cycle"],
 ["source project gate:","source-project-gate"],["historical claim","historical-claim"],
 ["source handoff","incomplete-handoff"],["source completion","completion-verification"],
 ["terminal source","verification-state"],["unmapped source state:","unmapped-state"],
 ["Supervisor review","supervisor-review"],["missing or conflicting lifecycle","manifest-membership"],
 ["task state disagrees","manifest-state"],["owner project","owner-mismatch"],
 ["decision branch","decision-mapping"],["duplicate task","duplicate-task"],
 ["missing authoritative","front-matter"],["missing or unsupported taskctl","source-protocol"],
 ["unsupported Braid","source-protocol"],["unsupported structured dependency","dependency-syntax"]
];
const issueClass=s=>classes.find(([p])=>s.startsWith(p))?.[1]??"unmapped-source-issue";
const mapIDs=(obj,prefix)=>Object.fromEntries(Object.keys(obj).sort().map((id,i)=>[id,prefix+String(i+1).padStart(4,"0")]));
const count=n=>{if(!Number.isSafeInteger(n)||n<0)throw Error("Unsafe cardinality");return n;};
await fs.mkdir(output,{recursive:true});
for(let n=0;n<4;n++){
 const kind=kinds[n],report=JSON.parse(await fs.readFile(inputs[n],"utf8"));
 if(report.kind!==kind)throw Error("Reports must be taskctl, Itur, CVAI, Braid in order");
 const s=report.snapshot,pmap=mapIDs(s.projects,"project-"),tmap=mapIDs(s.tasks,"TASK-"),smap=mapIDs(s.stages,"stage-");
 const external={},actors={};
 const dep=id=>tmap[id]??(external[id]??=("EXTERNAL-"+String(Object.keys(external).length+1).padStart(4,"0")));
 const actor=id=>actors[id]??=("actor-"+String(Object.keys(actors).length+1).padStart(4,"0"));
 const safe={schema_version:1,store_id:"structural-"+kind,revision:0,projects:{},stages:{},tasks:{},actors:{},policy:{}};
 for(const id of Object.keys(pmap)){const p=pmap[id];safe.projects[p]={id:p,title:"Synthetic project "+p};}
 for(const id of Object.keys(smap)){const stage=smap[id];safe.stages[stage]={id:stage,project_id:pmap[s.stages[id].project_id],title:"Synthetic stage "+stage};}
 for(const id of Object.keys(tmap)){
  const t=s.tasks[id],p=typeof t.provenance==="string"?JSON.parse(t.provenance):t.provenance;
  if(!states.has(t.state)||!sourceStates.has(p.source_state))throw Error("Unknown state requires an explicit anonymization mapping");
  const target=tmap[id],x={id:target,project_id:pmap[t.project_id],title:"Synthetic task "+target,state:t.state,provenance:{kind,store_id:"structural-"+kind,source_state:p.source_state}};
  if(t.stage_id)x.stage_id=smap[t.stage_id];
  if(t.scope)x.scope="Synthetic retained task scope.";
  if(t.steps?.length)x.steps=t.steps.map((_,i)=>"Synthetic step "+(i+1)+".");
  if(t.acceptance_criteria?.length)x.acceptance_criteria=t.acceptance_criteria.map((_,i)=>"Synthetic criterion "+(i+1)+".");
  if(t.dependencies?.length)x.dependencies=t.dependencies.map(dep);
  if(t.unresolved?.length)x.unresolved=t.unresolved.map(issueClass);
  if(t.implementers?.length)x.implementers=t.implementers.map(actor);
  if(t.wait_reason)x.wait_reason="Synthetic external condition.";
  if(t.retry_at)x.retry_at="2026-01-01T00:00:00Z";
  if(t.verification)x.verification=verification.has(t.verification)?t.verification:"unavailable";
  if(t.history?.length)x.history=t.history.map((_,i)=>({action:"source-record",reason:"Synthetic retained history entry "+(i+1)+"."}));
  if(t.evidence?.length)x.evidence=t.evidence.map((_,i)=>({kind:"source-evidence",summary:"Synthetic evidence "+(i+1)+"."}));
  safe.tasks[target]=x;
 }
 const issue_counts={};for(const i of report.issues){if(!issueCodes.has(i.code))throw Error("Unknown issue requires an explicit anonymization mapping");issue_counts[i.code]=(issue_counts[i.code]??0)+1;}
 const source_counts={projects:count(report.counts.projects),tasks:count(report.counts.tasks),tracker_only:count(report.counts.tracker_only),unresolved_tasks:count(report.counts.unresolved_tasks),source_states:{}};
 for(const key of Object.keys(report.counts.source_states).sort()){if(!sourceStates.has(key))throw Error("Unknown source state");source_counts.source_states[key]=count(report.counts.source_states[key]);}
 const doc={format_version:1,kind,description:"Allowlisted structural projection; arbitrary source strings and source record content are excluded.",source_counts,issue_counts,snapshot:safe};
 await fs.writeFile(path.join(output,kind+".json"),JSON.stringify(doc,null,2)+"\n");
}

}
if(typeof process!=="undefined"&&process.argv[1]&&path.resolve(process.argv[1])===fileURLToPath(import.meta.url)){const [out,...reports]=process.argv.slice(2);await project(out,reports);}
