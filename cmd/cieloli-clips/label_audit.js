// Both review modes use the same player. The form always edits current.id,
// even while a comparison recording from another ID is playing.
let turnRequest=0;
let allTurns=[];
function resetTurnPicker(){
  turnRequest++;
  allTurns=[];
  $('solo-filter').hidden=true;
  $('solo-only').checked=false;
  $('turn-picker').replaceChildren();
  $('turn-picker').hidden=true;
  $('all-turns').disabled=false;
}
function playRepresentative(voice){
  resetTurnPicker();
  audition=voice;sample=0;showSample(true);
}
function playSavedReference(voice,button){
  if(!voice.separated_sample){playRepresentative(voice);return;}
  const ref=voice.separated_sample;
  let player=button.parentElement.querySelector('audio');
  if(!player){
    player=document.createElement('audio');player.controls=true;
    player.setAttribute('aria-label',voice.id+' の登録済みの分離音');
    player.src=reviewRoot+'/r/'+encodeURIComponent(recording)+'/separation/'+ref.turn_index+'?channel='+ref.channel;
    player.onplay=()=>{for(const p of document.querySelectorAll('audio,video'))if(p!==player)p.pause();};
    button.after(player);
  }
  player.currentTime=0;player.play().catch(()=>{});
}
function selectTurns(voice,wanted,autoplay){
  const turns=$('solo-only').checked?allTurns.filter(clip=>!clip.overlap):allTurns;
  const picker=$('turn-picker');
  picker.replaceChildren(...turns.map((clip,i)=>new Option(
    time(clip.start_ms)+' – '+time(clip.end_ms)+(clip.overlap?'　同時発話':'　単独')+(clip.text?'　'+clip.text.slice(0,30):''),i
  )));
  picker.hidden=false;
  audition={...voice,excerpts:turns};
  sample=Math.max(0,turns.findIndex(clip=>clip.turn_index===wanted));
  showSample(autoplay);
}
async function openTurns(voice,wanted){
  resetTurnPicker();
  const request=turnRequest;
  audition=voice;sample=0;showSample(false);
  $('all-turns').disabled=true;
  try{
    const res=await fetch(reviewRoot+'/r/'+encodeURIComponent(recording)+'/turns/'+encodeURIComponent(voice.id));
    if(!res.ok)throw Error();
    const turns=await res.json();
    if(request!==turnRequest)return;
    if(!turns.length){
      $('audio-status').textContent='このIDの発話区間は保存されていません。';
      return;
    }
    allTurns=turns;
    $('solo-filter').hidden=false;
    $('solo-only').disabled=!turns.some(clip=>!clip.overlap);
    selectTurns(voice,wanted,wanted!==undefined);
    if($('solo-only').disabled)$('audio-status').textContent='このIDには単独と判定された発話区間がありません。';
  }catch{
    if(request===turnRequest)$('audio-status').textContent='発話一覧を読み込めませんでした。もう一度お試しください。';
  }finally{
    if(request===turnRequest)$('all-turns').disabled=false;
  }
}
$('all-turns').onclick=()=>{
  const voice=voices.find(v=>v.id===audition.id);
  if($('turn-picker').hidden)openTurns(voice);else playRepresentative(voice);
};
$('turn-picker').onchange=()=>{sample=Number($('turn-picker').value);showSample(true);};
$('solo-only').onchange=()=>selectTurns(audition,audition.excerpts[sample]?.turn_index,false);

function flagged(v){return !!(v.audit?.overlap_id||v.audit?.other||v.audit?.distant);}
function auditQueue(){
  const scope=$('audit-person').value;
  const rows=voices.filter(v=>scope==='mixed'?v.mixed:scope.startsWith('name:')?v.name===scope.slice(5):flagged(v));
  return rows.sort((a,b)=>Number(flagged(b))-Number(flagged(a)));
}
function renderAudit(voice){
  const people=$('audit-person'), scope=people.value;
  const names=new Map();
  for(const v of voices)if(v.name)names.set(v.name,(names.get(v.name)||0)+1);
  people.replaceChildren(new Option('要確認のID（'+voices.filter(flagged).length+'件）',''));
  for(const name of [...names.keys()].sort((a,b)=>a.localeCompare(b,'ja'))){
    people.add(new Option(name+'（'+names.get(name)+' ID）','name:'+name));
  }
  const mixed=voices.filter(v=>v.mixed).length;
  if(mixed)people.add(new Option('混在として登録済み（'+mixed+' ID）','mixed'));
  if(scope&&!Array.from(people.options).some(o=>o.value===scope)){
    people.add(new Option((scope==='mixed'?'混在として登録済み':scope.slice(5))+'（0 ID）',scope));
  }
  people.value=scope;
  const list=$('audit-id'), rows=auditQueue();
  list.replaceChildren(...rows.map(v=>new Option((flagged(v)?'要確認　':'')+v.id+'　'+(v.name||'混在扱い')+(v.name?(v.automatic?'（自動）':'（手動）'):''),v.id)));
  list.value=voice?.id||'';
  list.disabled=!rows.length;
  const box=$('audit-findings');box.replaceChildren();
  if(!voice)return;
  const line=(text,action,play)=>{
    const row=document.createElement('p');row.textContent=text+' ';
    if(play){
      const button=document.createElement('button');button.type='button';button.textContent=action;
      button.onclick=play;row.append(button);
    }
    box.append(row);
  };
  const a=voice.audit;
  if(a?.overlap_id){
    line('同じ名前の '+voice.id+' と '+a.overlap_id+' に同時発話の区間があります。','重なった場面を再生',()=>openTurns(voice,a.overlap_turn||0));
  }
  if(a?.other){
    const ref=a.other;
    line('「'+ref.name+'」の手動見本 '+ref.id+' に近い声です（類似度 '+ref.score.toFixed(2)+'）。','別名の見本を再生',e=>playSavedReference(voices.find(v=>v.id===ref.id),e.currentTarget));
  }
  if(a?.same){
    const ref=a.same;
    line((a.distant?'同じ名前の手動見本との類似度が低めです。':'')+'最も近い同名の見本は '+ref.id+'（類似度 '+ref.score.toFixed(2)+'）です。','同名の見本を再生',e=>playSavedReference(voices.find(v=>v.id===ref.id),e.currentTarget));
  }else if(voice.name){
    line(voice.can_remember?'この配信には比較できる同名の手動見本がありません。':'このIDには照合に使える代表音声の特徴量がありません。');
  }
  if(a?.same||a?.other)line('編集中のID　'+voice.id,'このIDの代表例を再生',()=>playRepresentative(voice));
}
if(auditMode){
  $('audit-person').onchange=()=>{
    if(saving)return;
    historyIDs.length=0;draw(auditQueue()[0],false);
  };
  $('audit-id').onchange=()=>{
    if(saving)return;
    const voice=voices.find(v=>v.id===$('audit-id').value);
    if(voice)draw(voice,false);
  };
}
