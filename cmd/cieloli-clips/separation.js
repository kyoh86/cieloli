let suggestedInput='', selectedStem=null, separationTurn=null, separationRequest=null;
if(!auditMode)$('review-scope').onchange=()=>{
  if(saving)return;
  historyIDs.length=0;next(false);
};
function clearSeparation(){
  if(suggestedInput && $('name').value===suggestedInput)$('name').value='';
  suggestedInput='';
  separationRequest?.abort();
  separationRequest=null;selectedStem=null;separationTurn=null;
  for(const player of $('stems').querySelectorAll('audio'))player.pause();
  $('stems').replaceChildren();$('separation-status').textContent='';
  $('separation').hidden=true;$('separate').disabled=false;
  $('group-review').disabled=saving;
  if(current){
    $('remember').disabled=!current.can_remember;
    if(!current.can_remember)$('remember').checked=false;
  }
}
function showSeparation(clip){
  const selectedTurn=clip?.turn_index??clip?.pair_turn;
  const index=selectedTurn!==undefined && clip.speakers?.length===2 && clip.end_ms-clip.start_ms>=1000
    ? selectedTurn : audition?.overlap_turn;
  const key=audition?.id+'-'+index;
  if(separationTurn?.key===key)return;
  clearSeparation();
  if(index==null || !clip)return;
  separationTurn={key,index};
  $('separate').textContent=index===selectedTurn?'この同時発話を2人の声に分けて聞く':audition.id+' の同時発話を2人の声に分けて聞く';
  $('separation').hidden=false;
  if(index===selectedTurn){
    $('separate').click();
  }
}
function chooseStem(index,channel,box,suggestion){
  if(saving)return;
  if(!$('name').value || (suggestedInput && $('name').value===suggestedInput)){
    suggestedInput=suggestion||'';$('name').value=suggestedInput;
  }
  selectedStem=channel?{turn_index:index,channel}:null;
  $('group-review').disabled=!!selectedStem;
  $('remember').disabled=!selectedStem&&!current.can_remember;
  if($('remember').disabled)$('remember').checked=false;
  box.querySelectorAll('input').forEach(el=>{el.checked=Number(el.value)===channel;});
  updateSaveText();
}
$('separate').onclick=async()=>{
  if(!separationTurn||saving)return;
  const {index}=separationTurn, box=$('stems'), status=$('separation-status');
  const ctrl=new AbortController();separationRequest=ctrl;
  $('separate').disabled=true;status.textContent=' 分離中…';
  try{
    const res=await fetch(reviewRoot+'/r/'+encodeURIComponent(recording)+'/separation/'+index,{signal:ctrl.signal});
    if(!res.ok)throw Error((await res.text()).trim());
    const data=await res.json();if(ctrl.signal.aborted)return;
    const original=document.createElement('a');
    original.href=mediaURL+'#t='+data.start_ms/1000+','+data.end_ms/1000;
    original.target='_blank';original.rel='noopener';original.textContent='元映像 '+time(data.start_ms)+' – '+time(data.end_ms);
    box.append(original);status.textContent='';
    const canChoose=current.id===audition.id&&!current.mixed;
    function choice(channel,text,suggestion){
      const label=document.createElement('label'),input=document.createElement('input');
      input.type='radio';input.name='stem-choice';input.value=channel;input.checked=channel===0;
      input.onchange=()=>chooseStem(index,channel,box,suggestion);label.append(input,' '+text);return label;
    }
    if(canChoose)box.append(choice(0,current.separated_sample?'保存済みの見本を使う':'通常の見本を使う'));
    for(const [i,track] of data.tracks.entries()){
      const row=document.createElement('div'), player=document.createElement('audio');
      const title='分離音 '+(i===0?'A':'B');
      row.className='row';
      row.append(title+(track.suggestion?'（名前の候補　'+track.suggestion+'）':''));
      player.controls=true;player.preload='none';player.setAttribute('aria-label',title);
      player.src='data:audio/wav;base64,'+track.wav;
      player.onplay=()=>{for(const p of document.querySelectorAll('audio,video'))if(p!==player)p.pause();};
      row.append(player);
      if(canChoose && track.can_register){
        row.append(choice(i+1,'この声を '+current.id+' の見本に使う',track.suggestion));
      }
      box.append(row);
    }
  }catch(err){
    if(!ctrl.signal.aborted){status.textContent=err.message;$('separate').disabled=false;}
  }
};
for(const player of players)player.addEventListener('play',()=>{
  for(const extra of document.querySelectorAll('#stems audio,#audit-findings audio'))extra.pause();
});
