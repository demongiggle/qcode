
(()=>{
const latestPrompt=document.querySelector('#latest-prompt'),latestPromptText=document.querySelector('#latest-prompt-text'),latestPromptMarker=document.querySelector('#latest-prompt-marker'),tabs=document.querySelector('#tabs'),out=document.querySelector('#transcript'),status=document.querySelector('#status'),interaction=document.querySelector('#interaction'),command=document.querySelector('#command'),form=document.querySelector('#form'),input=document.querySelector('#input'),send=document.querySelector('#send'),scroll=document.querySelector('#scroll'),waiting=document.querySelector('#waiting'),queuePanel=document.querySelector('#queue-panel'),queueToggle=document.querySelector('#queue-toggle'),queueList=document.querySelector('#queue-list');
let snapshot=null,active='',timer=0,closed=false,historyAtBeginning=false,promptNotice='';const drafts={},cleared={},queueExpanded={},queueScroll={},activityDetails={};
let sessionKey='',eventController=null;
const attention=document.getElementById('attention');
const interactionForms=new Map();
let selectedInteraction='';
let attentionKey='';
const authRequired=document.body.dataset.authRequired==='true';
const storageKey='qcode.remote.session:'+new URL(document.baseURI).pathname;
const events={close(){if(eventController)eventController.abort();eventController=null}};
input.disabled=true;send.disabled=true;
function lockSession(message){for(const id of imagesByAgent.keys())setImages(id,[]);closed=true;events.close();clearTimeout(timer);sessionKey='';snapshot=null;latestPromptText.textContent='';latestPrompt.hidden=true;try{sessionStorage.removeItem(storageKey)}catch(_){}input.disabled=true;send.disabled=true;waitingRunning=false;drawWaiting();detailsToggle.hidden=true;liveAction.hidden=true;liveLabel.textContent="";queuePanel.hidden=true;tabs.replaceChildren();attention.replaceChildren();attentionKey='';interactionForms.clear();interaction.replaceChildren();interaction.className='interaction';command.replaceChildren();command.className='command-panel';out.textContent='Run /remote in the terminal for a new login link.';out.className='transcript empty';status.textContent=message}
async function apiFetch(path,options={}){if(authRequired&&!sessionKey)throw new Error('Authorization required. Run /remote for a new login link.');const headers=new Headers(options.headers);if(authRequired)headers.set('Authorization','Bearer '+sessionKey);const r=await fetch(path,{...options,headers});if(authRequired&&r.status===401){lockSession('Session is no longer authorized. Run /remote for a new login link.');throw new Error('Session is no longer authorized. Run /remote for a new login link.')}return r}
function abortableDelay(ms,signal){return new Promise(resolve=>{if(signal.aborted){resolve();return}const finish=()=>{clearTimeout(id);signal.removeEventListener('abort',finish);resolve()};const id=setTimeout(finish,ms);signal.addEventListener('abort',finish,{once:true})})}
async function streamEvents(){
  events.close();
  const controller=new AbortController();
  eventController=controller;
  const signal=controller.signal;
  let delay=1000;
  while(!closed&&!signal.aborted){
    let reader;
    try{
      const r=await apiFetch('api/v1/events',{signal,cache:'no-store'});
      if(!r.ok)throw new Error('Live updates unavailable');
      if(!(r.headers.get('Content-Type')||'').startsWith('text/event-stream'))throw new Error('Invalid event stream');
      reader=r.body.getReader();
      const decoder=new TextDecoder();
      let pending='',event='',afterCR=false;
      const line=value=>{
        if(value===''){
          if(event==='refresh'||event==='runtime')schedule();
          event='';
        }else if(value.startsWith('event:'))event=value.slice(6).trim();
      };
      while(!closed&&!signal.aborted){
        const {value,done}=await reader.read();
        if(done)break;
        delay=1000;
        for(const char of decoder.decode(value,{stream:true})){
          if(afterCR){afterCR=false;if(char==='\n')continue}
          if(char==='\r'||char==='\n'){
            line(pending);pending='';afterCR=char==='\r';
          }else{
            pending+=char;
            if(pending.length>65536)throw new Error('Invalid event stream');
          }
        }
      }
    }catch(e){
      if(closed||signal.aborted)break;
    }finally{
      if(reader){try{await reader.cancel()}catch(_){}reader.releaseLock()}
    }
    if(closed||signal.aborted)break;
    status.textContent='Reconnecting…';
    await abortableDelay(delay,signal);
    delay=Math.min(delay*2,15000);
  }
}
async function login(){
  const fragment=new URLSearchParams(location.hash.slice(1));
  const token=fragment.get('login');
  if(token!==null)history.replaceState(null,'',location.pathname+location.search);
	if(!authRequired){closed=false;input.disabled=false;send.disabled=false;streamEvents();load();input.focus();return}
  try{
    const probe=storageKey+'.probe';
    sessionStorage.setItem(probe,'1');
    sessionStorage.removeItem(probe);
    sessionKey=sessionStorage.getItem(storageKey)||'';
  }catch(_){
    status.textContent='Browser session storage is unavailable. Enable it and reopen the login link.';
    return;
  }
  try{
    if(sessionKey){
      const r=await fetch('api/v1/snapshot',{headers:{Authorization:'Bearer '+sessionKey},cache:'no-store'});
      if(r.ok){
        snapshot=await r.json();
      }else if(r.status===401){
        sessionKey='';
        sessionStorage.removeItem(storageKey);
      }else{
        throw new Error('Unable to resume your session. Reload to retry.');
      }
    }
    if(!sessionKey){
      if(!token){lockSession('Authorization required. Open a new link from /remote.');return}
      status.textContent='Signing in…';
      const r=await fetch('api/v1/login',{
        method:'POST',headers:{'Content-Type':'application/json'},
        body:JSON.stringify({token}),cache:'no-store'
      });
      const result=await r.json();
      if(!r.ok){
        const messages={
          expired_link:'Login link expired after 3 minutes. Run /remote for a new link.',
          used_link:'Login link has already been used. Run /remote for a new link.',
          invalid_link:'Invalid login link. Run /remote for a new link.'
        };
        lockSession(messages[result.error]||'Unable to sign in. Run /remote for a new link.');
        return;
      }
      sessionKey=result.session_key;
      try{sessionStorage.setItem(storageKey,sessionKey)}catch(_){
        lockSession('Unable to save your browser session. Enable session storage and run /remote again.');
        return;
      }
    }
    closed=false;
    input.disabled=false;
    send.disabled=false;
    if(snapshot)render();
    streamEvents();
    load();
    input.focus();
  }catch(_){
    status.textContent=sessionKey?'Unable to connect. Reload to retry.':'Unable to sign in. Run /remote for a new login link.';
  }
}
/* Blue (4) and bright blue (12) are lifted so ANSI blue output, such as level 3+ markdown headings, stays readable on the dark transcript. */
const ansi16=['#000000','#800000','#008000','#808000','#6cb6ff','#800080','#008080','#c0c0c0','#808080','#ff0000','#00ff00','#ffff00','#9ccbff','#ff00ff','#00ffff','#ffffff'];
function schedule(){clearTimeout(timer);timer=setTimeout(load,70)}
async function load(){if(closed)return;try{const r=await apiFetch('api/v1/snapshot',{cache:'no-store'});if(!r.ok)throw new Error(await r.text());const next=await r.json();if(closed)return;snapshot=next;render()}catch(e){status.innerHTML='<span class="notice">'+escapeHTML(String(e))+'</span>'}}
function escapeHTML(s){return String(s).replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))}
function ansi256(n){n=Math.max(0,Math.min(255,n));if(n<16)return ansi16[n];if(n<232){const v=n-16,c=x=>x?55+x*40:0;return '#'+[c(Math.floor(v/36)),c(Math.floor(v/6)%6),c(v%6)].map(x=>x.toString(16).padStart(2,'0')).join('')}return '#'+(8+(n-232)*10).toString(16).padStart(2,'0').repeat(3)}
function ansiHTML(value){let state={},text='',html='';const css=()=>[state.fg&&'color:'+state.fg,state.bg&&'background-color:'+state.bg,state.bold&&'font-weight:700',state.dim&&'opacity:.65',state.italic&&'font-style:italic',state.underline&&'text-decoration:underline',state.strike&&'text-decoration:line-through'].filter(Boolean).join(';');const flush=()=>{if(!text)return;const style=css(),safe=escapeHTML(text);html+=style?'<span style="'+style+'">'+safe+'</span>':safe;text=''};for(let i=0;i<value.length;){if(value[i]==='\x1b'&&value[i+1]==='['){const end=value.indexOf('m',i+2);if(end>=0){flush();const codes=value.slice(i+2,end).split(';').map(x=>x===''?0:Number(x)||0);for(let j=0;j<codes.length;j++){const c=codes[j];if(c===0)state={};else if(c===1)state.bold=true;else if(c===2)state.dim=true;else if(c===3)state.italic=true;else if(c===4)state.underline=true;else if(c===9)state.strike=true;else if(c===22){state.bold=false;state.dim=false}else if(c===23)state.italic=false;else if(c===24)state.underline=false;else if(c===29)state.strike=false;else if(c===39)delete state.fg;else if(c===49)delete state.bg;else if(c>=30&&c<=37)state.fg=ansi16[c-30];else if(c>=90&&c<=97)state.fg=ansi16[c-90+8];else if(c>=40&&c<=47)state.bg=ansi16[c-40];else if(c>=100&&c<=107)state.bg=ansi16[c-100+8];else if((c===38||c===48)&&codes[j+1]===5&&j+2<codes.length){state[c===38?'fg':'bg']=ansi256(codes[j+2]);j+=2}else if((c===38||c===48)&&codes[j+1]===2&&j+4<codes.length){state[c===38?'fg':'bg']='rgb('+codes[j+2]+','+codes[j+3]+','+codes[j+4]+')';j+=4}}i=end+1;continue}}text+=value[i++]};flush();return html}
const spinnerFrames=['⠋','⠙','⠹','⠸','⠼','⠴','⠦','⠧','⠇','⠏'];
const waitingText=document.createElement('span'),waitingCancel=document.createElement('button');
let waitingRunning=false,waitingQueued=0,waitingFrame=0,waitingSummary=null;
waitingText.className='waiting-text';waitingText.setAttribute('aria-hidden','true');waitingCancel.type='button';waitingCancel.className='waiting-cancel';waitingCancel.textContent='Cancel active work';waitingCancel.onclick=async()=>{const target=active,summary=agents().find(x=>x.id===target);try{await promptAPI('api/v1/agents/'+encodeURIComponent(target)+'/cancel',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({observed_task_id:summary&&summary.active_task_id||''})});schedule()}catch(e){promptNotice=String(e);status.textContent=promptNotice;schedule()}};
function waitingDetails(summary,now=Date.now()){if(!summary)return '';if(summary.status==='waiting-for-approval')return ' · Waiting for input';const progress=summary.progress;if(!progress||!progress.summary)return '';const started=Date.parse(progress.started_at),seconds=Number.isFinite(started)?Math.max(0,Math.floor((now-started)/1000)):0;const elapsed=seconds>=3600?Math.floor(seconds/3600)+'h'+Math.floor(seconds%3600/60)+'m'+seconds%60+'s':seconds>=60?Math.floor(seconds/60)+'m'+seconds%60+'s':seconds+'s';return ' · '+elapsed+' · '+progress.summary}
function drawWaiting(){
  const state=waitingSummary && waitingSummary.status;
  const frame=spinnerFrames[waitingFrame%spinnerFrames.length];
  if(!liveAction.hidden){
    liveFrame.textContent=waitingRunning && state!=='closing' && state!=='waiting-for-approval'?'('+frame+')':'';
  }
  if(!waitingRunning){
    if(!waiting.hidden){waiting.hidden=true;waiting.replaceChildren()}
    return;
  }
  waiting.hidden=false;
  waitingCancel.hidden=state==='closing';
  const progress=waitingSummary && waitingSummary.progress && waitingSummary.progress.summary;
  let text='';
  if(state==='closing'){
    text='Closing agent · Cancellation pending';
  }else if(state==='waiting-for-approval'){
    text='Waiting for input';
  }else if(progress){
    const detailed=activityDetails[active];
    const modelPhase=progress==='Waiting for model response' || progress==='Receiving model response' || progress==='Receiving model thinking';
    text='Waiting ('+frame+')';
    if(detailed || !modelPhase)text+=waitingDetails(waitingSummary);
  }
  if(waitingQueued)text+=(text?' · ':'')+waitingQueued+' queued';
  if(waitingText.textContent!==text)waitingText.textContent=text;
  if(waiting.firstChild!==waitingText)waiting.replaceChildren(waitingText,waitingCancel);
}
setInterval(()=>{if(!waitingRunning)return;waitingFrame++;drawWaiting()},100);
function renderQueue(view){if(queuePanel.dataset.agent&&queuePanel.classList.contains('expanded'))queueScroll[queuePanel.dataset.agent]=queueList.scrollTop;const items=view&&view.queued_prompts||[];queuePanel.dataset.agent=active;if(!items.length){queueExpanded[active]=false;queueScroll[active]=0;queuePanel.hidden=true;queuePanel.classList.remove('expanded');queueList.replaceChildren();return}queuePanel.hidden=false;const expanded=!!queueExpanded[active];queuePanel.classList.toggle('expanded',expanded);queueToggle.setAttribute('aria-expanded',String(expanded));queueToggle.textContent='Pending '+items.length+' · Alt+Q: '+(expanded?'close · PgUp/PgDn: scroll':'expand');queueList.tabIndex=expanded?0:-1;let queueNumber=0;queueList.replaceChildren(...items.map((item,index)=>{const row=document.createElement('div');row.className='queue-item';row.setAttribute('role','listitem');row.textContent=(item.intent==='steer'?'Steer ('+item.state+')':(++queueNumber)+'.')+(item.source?' ['+item.source+(item.actor?': '+item.actor:'')+']':'')+' '+String(item.prompt||'');const remove=document.createElement('button');remove.type='button';remove.textContent='Remove';remove.disabled=item.state==='replanning';remove.onclick=async()=>{try{await promptAPI('api/v1/prompts/'+encodeURIComponent(item.request_id)+'/cancel',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({agent_id:active})});schedule()}catch(e){promptNotice=String(e);status.textContent=promptNotice;schedule()}};row.append(remove);return row}));queueList.scrollTop=expanded?queueScroll[active]||0:0}
function toggleQueue(){if(queuePanel.hidden)return;queueExpanded[active]=!queueExpanded[active];renderQueue((snapshot.presentation.views||[]).find(v=>v.id===active));if(queueExpanded[active])queueList.focus();else input.focus()}
queueToggle.onclick=toggleQueue;
queueList.onkeydown=e=>{if(e.key==='PageUp'||e.key==='PageDown'){e.preventDefault();queueList.scrollTop+=(e.key==='PageDown'?1:-1)*queueList.clientHeight}};
function jumpHistory(beginning){historyAtBeginning=beginning;scroll.scrollTop=beginning?0:scroll.scrollHeight}
document.querySelector('#history-home').onclick=()=>jumpHistory(true);
document.querySelector('#history-end').onclick=()=>jumpHistory(false);
scroll.onscroll=()=>{if(scroll.scrollTop>0)historyAtBeginning=false};
const detailsToggle=document.querySelector('#details-toggle'),liveAction=document.querySelector('#live-action'),liveLabel=document.querySelector('#live-action-label'),liveFrame=document.querySelector('#live-frame');
function toggleDetails(){
  if(!active||closed)return;
  const range=scroll.scrollHeight-scroll.clientHeight;
  const paused=range-scroll.scrollTop>=80, position=range>0?scroll.scrollTop/range:0;
  activityDetails[active]=!activityDetails[active];
  render();
  if(paused)scroll.scrollTop=position*Math.max(0,scroll.scrollHeight-scroll.clientHeight);
}
detailsToggle.onclick=toggleDetails;
document.addEventListener('keydown',e=>{
  if(e.ctrlKey&&!e.altKey&&!e.metaKey&&!e.shiftKey&&e.key.toLowerCase()==='o'&&active&&!closed){e.preventDefault();if(!e.repeat)toggleDetails();return}
  if(e.altKey&&e.key.toLowerCase()==='q'&&!e.ctrlKey&&!e.metaKey){e.preventDefault();toggleQueue();return}
  if(e.defaultPrevented||e.altKey||e.ctrlKey||e.metaKey||e.shiftKey)return;
  if(e.target.closest('input,textarea,select,[contenteditable],#command,#queue-list'))return;
  if(e.key==='Home'||e.key==='End'){e.preventDefault();jumpHistory(e.key==='Home')}
});
function renderLatestPrompt(view){const text=String(view&&view.latest_prompt||''),presentation=snapshot&&snapshot.presentation||{};latestPromptText.textContent=text;latestPromptMarker.textContent=presentation.prompt_marker||'✦';latestPrompt.hidden=!text;latestPrompt.style.color=presentation.prompt_color||'var(--prompt)';latestPrompt.style.backgroundColor=presentation.prompt_background||'var(--prompt-background)'}
function renderTranscript(v){
  function eventLabel(label, sub, isLast){
    const split=label.indexOf(' '), end=split<0?label.length:split;
    const marker=sub?(isLast?'   └─ ':'   ├─ '):'  ▸ ';
    return '<span class="action-label">'+marker+escapeHTML(label.slice(0,end))+'</span>'+escapeHTML(label.slice(end));
  }
  // Failed/untrusted sub-actions arrive as unlabelled retained trace lines
  // (tree connector, optional failure status, parallel verb, duration).
  // They are still children of the preceding parallel group.
  function isTreeChildLine(text){
    const plain=String(text||'').replace(/\x1b\[[0-9;]*m/g,'');
    return /^\s+(?:├─|└─|\+-|\\-) (?:✗ |! )?(?:Read|List|Search|View Image|Write|Edit) /.test(plain) && / \([^)]*\)\s*$/.test(plain);
  }
  const detailed=!!activityDetails[active], cutoff=cleared[active]||0;
  detailsToggle.hidden=true;
  detailsToggle.textContent=detailed?'ctrl+o collapse':'ctrl+o details';
  detailsToggle.setAttribute('aria-expanded',String(detailed));
  const start=Math.max(0,cutoff-(v&&v.base_id||0));
  let html='';
  let tailEvent=false;
  if(v && !detailed && v.compact_rows){
    const rows=v.compact_rows.filter(row=>row.index>=start);
    for(let i=rows.length-1;i>=0;i--){
      if(rows[i].label || v.lines[rows[i].index]){tailEvent=!!rows[i].label;break}
    }
    html=rows.map((row,i)=>{
      let isLast=false;
      if(row.sub_action){
        isLast=true;
        for(let j=i+1;j<rows.length;j++){
          if(rows[j].label){isLast=!rows[j].sub_action;break}
          if(isTreeChildLine(v.lines[rows[j].index])){isLast=false;break}
        }
      }
      return row.label?'<span class="action-summary" data-tone="'+escapeHTML(row.tone||'tool')+'"><span class="action-summary-text">'+eventLabel(row.label, row.sub_action, isLast)+'</span></span>':ansiHTML(v.lines[row.index]);
    }).join('\n');
  }else if(v){
    html=ansiHTML(v.lines.slice(start).join('\n'));
  }
  liveAction.hidden=!(v && v.live_action);
  liveAction.dataset.tone=v && v.live_tone || 'tool';
  liveLabel.innerHTML=liveAction.hidden?'':eventLabel(v.live_action);
  out.innerHTML=html||(liveAction.hidden?'No transcript yet.':'');
  out.className='transcript '+(html?'':'empty');
  if(v && v.status==='running' && (!liveAction.hidden || tailEvent)){
    let host=liveAction;
    if(liveAction.hidden){
      const events=out.querySelectorAll('.action-summary');
      host=events[events.length-1];
    }
    if(host){host.append(detailsToggle);detailsToggle.hidden=false}
  }
}
function render(){if(!snapshot||!snapshot.presentation)return;const live=new Set(agents().map(a=>a.id));const views=(snapshot.presentation.views||[]).filter(v=>live.has(v.id));for(const cache of [drafts,cleared,queueExpanded,queueScroll,activityDetails])for(const id of Object.keys(cache))if(!live.has(id))delete cache[id];for(const id of imagesByAgent.keys())if(!live.has(id))setImages(id,[]);const selectedClosed=!!active&&!live.has(active);if(command.dataset.agent&&!live.has(command.dataset.agent))closeCommand();if(!views.some(v=>v.id===active)){active=selectedClosed&&views.some(v=>v.id==='main')?'main':views.some(v=>v.id===snapshot.presentation.active)?snapshot.presentation.active:(views[0]&&views[0].id)||'';input.value=drafts[active]||'';renderImages();}tabs.replaceChildren(...views.map(v=>{const b=document.createElement('button');b.className='tab '+(v.id===active?'active ':'')+(v.status==='running'?'running':'');b.textContent=(v.name||v.id)+(v.status==='closing'?' · closing':'');b.onclick=()=>selectAgent(v.id);return b}));const v=views.find(v=>v.id===active);const nearBottom=!historyAtBeginning&&scroll.scrollHeight-scroll.scrollTop-scroll.clientHeight<80;renderLatestPrompt(v);renderTranscript(v);status.innerHTML=ansiHTML(v&&v.status_bar||snapshot.presentation.status_bar||'Connecting to qcode…')+(promptNotice?'<span class="notice">'+escapeHTML(promptNotice)+'</span>':'');const activeSummary=agents().find(x=>x.id===active);waitingSummary=activeSummary||null;waitingRunning=!!activeSummary&&!!activeSummary.active_task_id;waitingQueued=waitingRunning&&activeSummary.queue_depth||0;if(!waitingRunning)waitingFrame=0;drawWaiting();send.textContent=activeSummary&&activeSummary.active_task_id?'Steer':'Send';document.getElementById('queue-submit').hidden=!(activeSummary&&activeSummary.active_task_id);renderQueue(v);renderInteractions(snapshot.runtime.interactions||[]);if(historyAtBeginning)scroll.scrollTop=0;else if(nearBottom)scroll.scrollTop=scroll.scrollHeight}
function selectAgent(id, interactionID=''){
  drafts[active]=input.value;
  active=id;
  input.value=drafts[active]||'';renderImages();
  selectedInteraction=interactionID;
  historyAtBeginning=false;
  render();
}
function renderInteractions(items){
  const ids=new Set(items.map(item=>item.id));
  for(const id of interactionForms.keys())if(!ids.has(id))interactionForms.delete(id);

  const item=items.find(item=>item.agent_id===active&&item.id===selectedInteraction)
    ||items.find(item=>item.agent_id===active);
  const name=id=>(agents().find(agent=>agent.id===id)||{}).name||id;
  const displayedID=(item||{}).id||'';
  const key=JSON.stringify([displayedID,items.map(item=>[item.id,name(item.agent_id)])]);
  if(key!==attentionKey){
    attentionKey=key;
    const counts=new Map();
    attention.replaceChildren(...items.map(pending=>{
      const agent=name(pending.agent_id);
      const count=(counts.get(pending.agent_id)||0)+1;
      counts.set(pending.agent_id,count);
      const button=document.createElement('button');
      button.type='button';
      button.textContent=agent+' needs input'+(count===1?'':' ('+count+')');
      button.setAttribute('aria-pressed',String(pending.id===displayedID));
      button.onclick=()=>{
        selectAgent(pending.agent_id,pending.id);
        const _h=interaction.querySelector('h2'); if(_h)_h.focus();
      };
      return button;
    }));
  }

  interaction.classList.toggle('open',!!item);
  if(!item){
    if(interaction.firstChild)interaction.replaceChildren();
    return;
  }
  let panel=interactionForms.get(item.id);
  if(!panel){
    panel=interactionForm(item,name(item.agent_id));
    interactionForms.set(item.id,panel);
  }
  if(interaction.firstChild!==panel)interaction.replaceChildren(panel);
}
function interactionForm(item,agent){
  let payload={};
  try{payload=typeof item.payload==='string'?JSON.parse(item.payload):item.payload||{}}catch(_){}
  const panel=document.createElement('form');
  const title=document.createElement('h2');
  title.className='interaction-title';
  title.style.font='inherit';
  title.style.marginTop='0';
  title.tabIndex=-1;
  const choices=document.createElement('div');
  choices.className='choices';
  const error=document.createElement('div');
  error.className='interaction-error';
  error.setAttribute('role','alert');
  panel.append(title);
  panel.onsubmit=e=>e.preventDefault();
  let submitting=false;
  const submit=async value=>{
    if(closed||submitting)return;
    submitting=true;
    error.textContent='';
    const buttons=Array.from(choices.querySelectorAll('button'));
    for(const button of buttons)button.disabled=true;
    try{
      const result=await apiFetch('api/v1/interactions/'+encodeURIComponent(item.id)+'/resolve',{
        method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({value})
      });
      if(result.status===404||result.status===409){
        promptNotice='This request was already answered or withdrawn.';
        schedule();
        return;
      }
      if(!result.ok)throw new Error(await result.text());
      schedule();
    }catch(e){
      error.textContent=String(e.message||e);
      submitting=false;
      for(const button of buttons)button.disabled=false;
    }
  };
  const choice=(label,value)=>{
    const button=document.createElement('button');
    button.type='button';
    button.textContent=label;
    button.onclick=()=>submit(value);
    choices.append(button);
  };
  if(item.kind==='questions'){
    title.textContent=agent+' needs input';
    const questions=Array.isArray(payload)?payload:[];
    const answers=questions.map((question,index)=>questionField(panel,question,item.id+'-'+index));
    const button=document.createElement('button');
    button.type='submit';
    button.textContent='Submit answers';
    choices.append(button);
    panel.onsubmit=e=>{
      e.preventDefault();
      const values=answers.map(answer=>answer());
      if(values.some(value=>!value.trim())){
        error.textContent='Answer every question before submitting.';
        return;
      }
      submit(values);
    };
  }else if(item.kind==='directory_approval'){
    title.textContent=agent+' requests directory access: '+(payload.requested||'');
    choice('Grant '+(payload.proposed||'requested path'),{selected:'',approved:true});
    choice('Deny',{selected:'',approved:false});
  }else if(item.kind==='learning_approval'){
    title.textContent=agent+' proposes global learning changes';
    choice('Apply',true);
    choice('Reject',false);
  }else if(item.kind==='skill_plan_decision'){
    title.textContent=agent+' has a skill draft ready';
    choice('Create skill','create');
    choice('Stay in Skill Plan mode','stay');
  }else if(item.kind==='plan_decision'){
    title.textContent=agent+' has a plan ready';
    choice('Start implementation','implement');
    choice('Select provider/model/thinking and start implementation','implement_with_model');
    choice('Stay in Plan mode','stay');
  }else{
    title.textContent=agent+' has a request that must be addressed in the terminal';
  }
  panel.append(choices,error);
  return panel;
}
function questionField(panel,question,id){
  const row=document.createElement('div');
  row.className='interaction-question';
  const label=document.createElement('label');
  label.htmlFor=id;
  label.textContent=question.Text||question.text||'Answer';
  const options=question.Options||question.options||[];
  const custom=document.createElement('input');
  custom.autocomplete='off';
  row.append(label);
  panel.append(row);
  if(!options.length){
    custom.id=id;
    custom.required=true;
    row.append(custom);
    return ()=>custom.value;
  }

  const select=document.createElement('select');
  select.id=id;
  select.required=true;
  const descriptions=question.OptionDescriptions||question.option_descriptions||[];
  const addOption=(text,value)=>{
    const option=document.createElement('option');
    option.textContent=text;
    option.value=value;
    select.append(option);
  };
  addOption('Select an answer','');
  options.forEach((option,index)=>{
    addOption(option+(descriptions[index]?' · '+descriptions[index]:''),String(index));
  });
  row.append(select);
  if(question.AllowCustom||question.allow_custom){
    addOption('Other…','custom');
    custom.hidden=true;
    custom.setAttribute('aria-label','Custom answer');
    row.append(custom);
    select.onchange=()=>{
      custom.hidden=select.value!=='custom';
      custom.required=!custom.hidden;
      if(!custom.hidden)custom.focus();
    };
  }
  return ()=>{
    if(select.value==='')return '';
    if(select.value==='custom')return custom.hidden?'':custom.value;
    return options[Number(select.value)]||'';
  };
}
async function downloadExport(line){
  const argument=line.replace(/^\/export(?:\s+|$)/,'').trim();
  try{
    const r=await apiFetch('api/v1/export?mode='+encodeURIComponent(argument),{cache:'no-store'});
    if(!r.ok)throw new Error(await r.text());
    const blob=await r.blob();
    const disposition=r.headers.get('Content-Disposition')||'';
    const match=disposition.match(/filename="?([^";]+)"?/);
    const a=document.createElement('a');
    a.href=URL.createObjectURL(blob);
    a.download=match?match[1]:'qcode-session.html';
    document.body.appendChild(a);a.click();a.remove();
    setTimeout(()=>URL.revokeObjectURL(a.href),1000);
    input.value='';
    status.textContent='Downloaded '+a.download;
  }catch(e){status.textContent=String(e)}
}
async function postLine(line){const r=await apiFetch('api/v1/actions',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({line})});if(!r.ok)throw new Error(await r.text())}
function clearComposerLine(target,line){
  if(active!==target||line===undefined||input.value.trim()!==line)return;
  input.value='';
  drafts[target]='';
}
async function submitLine(line,composerLine){
  const target=active;
  send.disabled=true;
  try{
    await postLine(line);
    clearComposerLine(target,composerLine);
    schedule();
  }catch(e){
    status.innerHTML='<span class="notice">'+escapeHTML(String(e))+'</span>';
  }finally{
    send.disabled=closed;
    if(!closed&&active===target)input.focus();
  }
}
async function submitSettings(target,settings,composerLine){
  if(!target){
    promptNotice='Select an agent first.';
    status.textContent=promptNotice;
    return;
  }
  try{
    const response=await apiFetch('api/v1/agents/'+encodeURIComponent(target)+'/settings',{
      method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(settings)
    });
    if(!response.ok)throw new Error(await response.text());
    clearComposerLine(target,composerLine);
    promptNotice='Settings updated for '+((agents().find(agent=>agent.id===target)||{}).name||target)+'.';
    schedule();
  }catch(e){
    promptNotice=String(e.message||e);
    status.textContent=promptNotice;
  }
}
function closeCommand(){delete command.dataset.agent;command.replaceChildren();command.className='command-panel';command.onkeydown=null;input.focus()}
function openCommand(title,help,placeholder,onSubmit,submitLabel='Apply'){command.replaceChildren();command.className='command-panel open';const heading=document.createElement('div');heading.className='command-title';heading.textContent=title;const hint=document.createElement('div');hint.className='command-help';hint.textContent=help;const field=document.createElement('input');field.placeholder=placeholder;field.autocomplete='off';const actions=document.createElement('div');actions.className='command-actions';const apply=document.createElement('button');apply.textContent=submitLabel;const cancel=document.createElement('button');cancel.className='cancel';cancel.type='button';cancel.textContent='Cancel';const commit=()=>{const value=field.value.trim();if(!value)return;closeCommand();onSubmit(value)};apply.onclick=commit;cancel.onclick=closeCommand;field.onkeydown=e=>{if(e.key==='Escape'){e.preventDefault();closeCommand()}if(e.key==='Enter'){e.preventDefault();commit()}};actions.append(apply,cancel);command.append(heading,hint,field,actions);field.focus()}
function openCloseAgent(name){command.dataset.agent=name;command.replaceChildren();command.className='command-panel open';const heading=document.createElement('div');heading.className='command-title';heading.textContent='Close agent '+name+'?';const hint=document.createElement('div');hint.className='command-help';hint.textContent='This matches the TUI confirmation step.';const actions=document.createElement('div');actions.className='command-actions';const close=document.createElement('button');close.textContent='Close agent';close.onclick=()=>{closeCommand();submitLine('/agent close '+name+' --yes')};const cancel=document.createElement('button');cancel.className='cancel';cancel.type='button';cancel.textContent='Cancel';cancel.onclick=closeCommand;actions.append(close,cancel);command.append(heading,hint,actions);command.tabIndex=0;command.onkeydown=e=>{if(e.key==='Escape'){e.preventDefault();closeCommand()}};close.focus()}
async function catalog(target='',model=''){
  const query=new URLSearchParams();
  if(target)query.set('agent_id',target);
  if(model)query.set('model',model);
  const r=await apiFetch('api/v1/catalog?'+query,{cache:'no-store'});
  if(!r.ok)throw new Error(await r.text());
  return r.json();
}
function agents(){return snapshot&&snapshot.runtime&&snapshot.runtime.agents||snapshot&&snapshot.presentation&&snapshot.presentation.agents||[]}
function activeModel(){const item=agents().find(x=>x.id===active)||agents().find(x=>x.id===(snapshot&&snapshot.presentation&&snapshot.presentation.active));return item&&item.model||''}
function selectorItem(label,value,current=false){return{label:String(label||value),value:String(value),current:!!current}}
function openList(title,help,items,selected,multi,apply){command.dataset.agent=active;command.replaceChildren();command.className='command-panel open';const heading=document.createElement('div');heading.className='command-title';heading.textContent=title;const hint=document.createElement('div');hint.className='command-help';hint.textContent=help;const filter=document.createElement('input');filter.placeholder='Type to filter';filter.autocomplete='off';const list=document.createElement('div');list.className='selector-list';const chosen=new Set(selected||[]);const draw=()=>{list.replaceChildren();const query=filter.value.trim().toLowerCase();const matches=items.filter(item=>item.label.toLowerCase().includes(query));if(!matches.length){const empty=document.createElement('div');empty.className='selector-empty';empty.textContent=query?'No matching entries.':'No entries available.';list.append(empty);return}for(const item of matches){const button=document.createElement('button');button.type='button';button.className='cancel';const label=document.createElement('span');label.textContent=(chosen.has(item.value)?(multi?'[x] ':'> '):(multi?'[ ] ':'  '))+item.label;button.append(label);if(item.current){const badge=document.createElement('span');badge.className='selector-current';badge.textContent='Current';button.append(badge)}button.onclick=()=>{if(multi){if(chosen.has(item.value))chosen.delete(item.value);else chosen.add(item.value)}else{chosen.clear();chosen.add(item.value)}draw()};list.append(button)}};const actions=document.createElement('div');actions.className='command-actions';const ok=document.createElement('button');ok.textContent='Apply';const cancel=document.createElement('button');cancel.className='cancel';cancel.type='button';cancel.textContent='Cancel';const commit=()=>{const values=[...chosen];closeCommand();apply(values)};ok.onclick=commit;cancel.onclick=closeCommand;filter.oninput=draw;filter.onkeydown=e=>{if(e.key==='Escape'){e.preventDefault();closeCommand()}if(e.key==='Enter'){e.preventDefault();commit()}};actions.append(ok,cancel);command.append(heading,hint,filter,list,actions);draw();filter.focus()}
function openSkillList(title,help,skills,apply){
  command.dataset.agent=active;
  command.replaceChildren();
  command.className='command-panel open';
  const heading=document.createElement('div');heading.className='command-title';heading.textContent=title;
  const hint=document.createElement('div');hint.className='command-help';hint.textContent=help;
  const filter=document.createElement('input');filter.placeholder='Type to filter';filter.autocomplete='off';
  const list=document.createElement('div');list.className='selector-list';
  const modes=new Map();
  for(const s of skills){
    if(s.selected)modes.set(s.name,s.always?2:1);
  }
  const draw=()=>{
    list.replaceChildren();
    const query=filter.value.trim().toLowerCase();
    const matches=skills.filter(s=>(s.name+' '+(s.description||'')).toLowerCase().includes(query));
    if(!matches.length){
      const empty=document.createElement('div');empty.className='selector-empty';empty.textContent=query?'No matching entries.':'No entries available.';list.append(empty);return;
    }
    for(const s of matches){
      const mode=modes.get(s.name)||0;
      const box=mode===2?'[*] ':mode===1?'[x] ':'[ ] ';
      const modeTag=mode===2?(s.autoload?' (auto-always)':' (always)'):(s.autoload?' (auto)':'');
      const button=document.createElement('button');button.type='button';button.className='cancel';
      const label=document.createElement('span');
      label.textContent=box+s.name+(s.description?' — '+s.description:'')+modeTag;
      button.append(label);
      button.onclick=()=>{
        const next=(mode+1)%3;
        if(next===0)modes.delete(s.name);else modes.set(s.name,next);
        draw();
      };
      list.append(button);
    }
  };
  const actions=document.createElement('div');actions.className='command-actions';
  const ok=document.createElement('button');ok.textContent='Apply';
  const cancel=document.createElement('button');cancel.className='cancel';cancel.type='button';cancel.textContent='Cancel';
  const commit=()=>{
    const values=[];
    for(const s of skills){
      const mode=modes.get(s.name)||0;
      if(mode===2)values.push(s.name+'!');
      else if(mode===1)values.push(s.name);
    }
    closeCommand();
    apply(values);
  };
  ok.onclick=commit;cancel.onclick=closeCommand;filter.oninput=draw;
  filter.onkeydown=e=>{if(e.key==='Escape'){e.preventDefault();closeCommand()}if(e.key==='Enter'){e.preventDefault();commit()}};
  actions.append(ok,cancel);
  command.append(heading,hint,filter,list,actions);
  draw();
  filter.focus();
}
let modelChoiceRequest=0;
async function chooseModel(data,kind,model,target,label){
  let thinking=data.thinking&&data.thinking[model];
  const request=++modelChoiceRequest;
  if(data.deferred_thinking&&!thinking){
    try{
      const selected=await catalog(target,model);
      if(request!==modelChoiceRequest||target!==active||command.classList.contains('open'))return;
      thinking=selected.thinking&&selected.thinking[model];
    }catch(e){
      if(request===modelChoiceRequest&&target===active)status.textContent=String(e.message||e);
      return;
    }
  }
  const apply=level=>{
    if(kind==='agent-model')submitLine('/agent new '+model+(level?' '+level:''));
    else submitSettings(target,{model,thinking:level});
  };
  if(!thinking||!Array.isArray(thinking.levels)||!thinking.levels.length){
    apply('');
    return;
  }
  const levels=thinking.levels.map(x=>selectorItem(x,x));
  if(data.deferred_thinking)levels.unshift(selectorItem('Model default',''));
  const current=thinking.current?[thinking.current]:data.deferred_thinking?['']:[];
  openList('Select thinking level'+label,'Choose a thinking level. Cancel leaves the model unchanged.',levels,current,false,v=>{if(v.length)apply(v[0])});
}
async function openCatalogSelector(kind,line){
  const target=active, scoped=['model','tool','skill'].includes(kind);
  const name=(agents().find(agent=>agent.id===target)||{}).name||target;
  const label=scoped?' for '+name:'';
  try{
    const data=await catalog(scoped?target:'');
    if(target!==active)return;
    clearComposerLine(target,line);
    if(kind==='model'||kind==='agent-model'){
      const items=(data.models||[]).map(x=>selectorItem(x,x));
      const title=kind==='agent-model'?'New agent':'Select model'+label;
      const help=kind==='agent-model'?'Choose a model for the new agent.':'Choose a model for '+name+'.';
      const current=activeModel();
      openList(title,help,items,items.some(item=>item.value===current)?[current]:[],false,v=>v[0]&&chooseModel(data,kind,v[0],target,label));
      return;
    }
    if(kind==='tool'){
      const tools=data.tools||[];
      const items=tools.map(x=>selectorItem(x.name+(x.enabled?' · on':' · off'),x.name));
      const selected=tools.filter(x=>x.enabled).map(x=>x.name);
      openList('Select tools'+label,'Toggle the tools you want to change.',items,selected,true,v=>{
        const updates=tools.filter(x=>x.enabled!==v.includes(x.name));
        if(updates.length)submitSettings(target,{tools:Object.fromEntries(updates.map(x=>[x.name,v.includes(x.name)]))});
      });
      return;
    }
    if(kind==='skill'){
      const skills=data.skills||[];
      openSkillList('Select skills'+label,'Click to cycle: off [ ] -> lazy [x] -> always [*].',skills,v=>{
        submitSettings(target,{skills:v});
      });
      return;
    }
    if(kind==='resume'){
      const items=(data.sessions||[]).map(x=>{const when=x.recency||x.left||x.saved||x.created;let date='';try{if(when)date=' · '+new Date(when).toLocaleString()}catch(_){}const preview=x.problem?'Unavailable: '+x.problem:(x.busy?'Open elsewhere: ':'')+x.preview;return selectorItem(preview+(x.agent_count?' · '+x.agent_count+' agents':'')+date,x.id,x.current)});
      openList('Resume session','Choose a saved session. The Current badge marks the open session.',items,[],false,v=>v[0]&&submitLine('/resume '+v[0]));
      return;
    }
    const items=agents().map(x=>selectorItem(x.id+' · '+(x.name||x.id)+' · '+(x.model||'unknown')+' · '+(x.status||'unknown'),x.id));
    openList('Switch agent','Choose an agent tab to make active in qcode.',items,[active],false,v=>{if(v[0]){selectAgent(v[0]);submitLine('/agent switch '+v[0])}});
  }catch(e){
    status.innerHTML='<span class="notice">'+escapeHTML(String(e))+'</span>';
  }
}
function handleSettingsLine(line){
  const [command,...args]=line.split(/\s+/);
  if(command==='/model'&&args.length>=1&&args.length<=2){
    submitSettings(active,{model:args[0],thinking:args[1]||''},line);
    return true;
  }
  if(command==='/tool'&&args.length===2&&['on','off'].includes(args[1])){
    submitSettings(active,{tools:{[args[0]]:args[1]==='on'}},line);
    return true;
  }
  if(command==='/skill'&&args.length){
    submitSettings(active,{skills:args.join(' ').split(',')},line);
    return true;
  }
  if(['/model','/tool','/skill'].includes(command)){
    promptNotice='Invalid '+command+' arguments.';
    status.textContent=promptNotice;
    return true;
  }
  return false;
}
function handleCommand(line){if(line==='/model'){openCatalogSelector('model',line);return true}if(line==='/tool'){openCatalogSelector('tool',line);return true}if(line==='/skill'){openCatalogSelector('skill',line);return true}if(line==='/resume'){openCatalogSelector('resume',line);return true}if(line==='/agent'||line==='/agent new'){openCatalogSelector('agent-model',line);return true}if(line==='/agent list'||line==='/agent switch'){openCatalogSelector('agent',line);return true}const switching=line.match(/^\/agent switch\s+(\S+)$/);if(switching){const id=switching[1];if(!agents().some(x=>x.id===id)){status.innerHTML='<span class="notice">Unknown agent: '+escapeHTML(id)+'</span>';return true}clearComposerLine(active,line);selectAgent(id);submitLine('/agent switch '+id);return true}const closing=line.match(/^\/agent close\s+(\S+)$/);if(closing){clearComposerLine(active,line);openCloseAgent(closing[1]);return true}return false}
async function promptAPI(path,options){const r=await apiFetch(path,options);if(!r.ok)throw new Error(await r.text());return r}
const attachments=document.getElementById('attachments');
const picker=document.getElementById('image-files');
const imagesByAgent=new Map();
let submitting=false;

function imagesFor(id){
  return imagesByAgent.get(id)||[];
}

function setImages(id,images){
  for(const item of imagesFor(id)){
    if(!images.includes(item))URL.revokeObjectURL(item.url);
  }
  if(images.length)imagesByAgent.set(id,images);
  else imagesByAgent.delete(id);
  if(id===active)renderImages();
}

function renderImages(){
  attachments.replaceChildren();
  for(const [index,item] of imagesFor(active).entries()){
    const button=document.createElement('button');
    button.type='button';
    button.title='Remove '+item.file.name;
    button.setAttribute('aria-label','Remove image '+(index+1));
    const img=document.createElement('img');
    img.src=item.url;
    img.alt='';
    button.append(img,'#'+(index+1)+' ×');
    button.onclick=()=>{
      setImages(active,imagesFor(active).filter(other=>other!==item));
      input.focus();
    };
    attachments.append(button);
  }
}

function attachImages(files){
  if(closed||input.disabled||!active||!files.length)return;
  for(const file of files){
    if(!['image/png','image/jpeg','image/webp','image/gif'].includes(file.type)||file.size>20*1024*1024){
      promptNotice='Choose PNG, JPEG, WebP or GIF images up to 20 MiB each.';
      status.textContent=promptNotice;
      return;
    }
  }
  promptNotice='';
  setImages(active,imagesFor(active).concat(files.map(file=>({file,url:URL.createObjectURL(file)}))));
  input.focus();
}

document.getElementById('attach').onclick=()=>{if(!input.disabled)picker.click()};
picker.onchange=()=>{attachImages(Array.from(picker.files));picker.value=''};
input.onpaste=event=>{
  const files=Array.from(event.clipboardData.files).filter(file=>file.type.startsWith('image/'));
  if(files.length){event.preventDefault();attachImages(files)}
};
form.ondragover=event=>event.preventDefault();
form.ondrop=event=>{
  if(!event.dataTransfer.files.length)return;
  event.preventDefault();
  attachImages(Array.from(event.dataTransfer.files));
};
input.onkeydown=event=>{
  if(event.key==='Backspace'&&input.selectionStart===0&&input.selectionEnd===0&&imagesFor(active).length){
    event.preventDefault();
    setImages(active,imagesFor(active).slice(0,-1));
  }
};

async function submitPrompt(intent){
  const target=active,line=input.value.trim(),summary=agents().find(x=>x.id===target);
  const images=imagesFor(target);
  if(submitting||closed||(!line&&!images.length))return;
  const metadata=JSON.stringify({agent_id:target,observed_task_id:summary&&summary.active_task_id||'',prompt:line,intent});
  const options={method:'POST'};
  if(images.length){
    options.body=new FormData();
    options.body.append('prompt',metadata);
    for(const image of images)options.body.append('image',image.file,'image');
  }else{
    options.headers={'Content-Type':'application/json'};
    options.body=metadata;
  }
  submitting=true;
  send.disabled=true;
  try{
    await promptAPI('api/v1/prompts',options);
    promptNotice='';
    setImages(target,imagesFor(target).filter(item=>!images.includes(item)));
    if(active===target){
      if(input.value.trim()===line)input.value='';
      drafts[target]=input.value;
    }else if((drafts[target]||'').trim()===line)drafts[target]='';
    schedule();
  }catch(e){
    promptNotice=String(e);
    status.textContent=promptNotice;
  }finally{
    submitting=false;
    send.disabled=closed;
  }
}
 document.getElementById('queue-submit').onclick=()=>submitPrompt('queue');
 form.onsubmit=e=>{e.preventDefault();const line=input.value.trim();if(!line&&!imagesFor(active).length)return;if(line==='/exit'||line==='/quit'){closed=true;events.close();status.textContent='Disconnected';send.disabled=true;input.disabled=true;waitingRunning=false;drawWaiting();renderInteractions([]);return}if(line==='/clear'){const v=(snapshot.presentation.views||[]).find(v=>v.id===active);cleared[active]=v?(v.base_id||0)+Math.max(0,v.lines.length-1):0;input.value='';render();return}if(/^\/export(?:\s|$)/.test(line)){downloadExport(line);return}if(handleCommand(line)||handleSettingsLine(line))return;if(line.startsWith('/'))submitLine(line,line);else submitPrompt('automatic')};
login();
// Pasting a fresh login link into an already-open tab only changes its fragment.
// Reload that document so the normal login bootstrap exchanges the new token.
window.addEventListener('hashchange',()=>{if(new URLSearchParams(location.hash.slice(1)).has('login'))location.reload()});
window.addEventListener('pagehide',()=>events.close());
        window.addEventListener('pageshow',e=>{if(e.persisted&&!closed&&(!authRequired||sessionKey)){streamEvents();load()}})
})();
