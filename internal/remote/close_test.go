package remote

import (
	"os/exec"
	"strings"
	"testing"
)

// Execute the shipped render functions against a minimal DOM. This checks
// client-local selection and caches, which server snapshot tests cannot cover.
func TestBrowserCloseReconcilesStaleViewsAndCaches(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	var functions []string
	for _, line := range strings.Split(appJS, "\n") {
		for _, name := range []string{"render", "agents", "closeCommand"} {
			if strings.HasPrefix(line, "function "+name+"(") {
				functions = append(functions, line)
			}
		}
	}
	for _, block := range [][2]string{{"function imagesFor(", "function attachImages("}, {"function drawWaiting(", "setInterval("}, {"function renderTranscript(", "function render(){"}} {
		start := strings.Index(appJS, block[0])
		if start < 0 {
			t.Fatal("missing browser function", block[0])
		}
		end := strings.Index(appJS[start:], block[1])
		if end < 0 {
			t.Fatal("missing end of browser function", block[0])
		}
		functions = append(functions, appJS[start:start+end])
	}
	if len(functions) != 6 {
		t.Fatal("browser render functions missing")
	}
	harness := `
const assert=require('assert').strict;
function element(){return {dataset:{},children:[],value:'',textContent:'',innerHTML:'',hidden:false,className:'',classList:{contains(){return false}},replaceChildren(...nodes){this.children=nodes;this.firstChild=nodes[0]},setAttribute(name,value){this[name]=value},append(node){this.children.push(node)},querySelectorAll(){return [this]},focus(){},scrollHeight:0,scrollTop:0,clientHeight:0}}
const tabs=element(),out=element(),status=element(),interaction=element(),command=element(),input=element(),send=element(),scroll=element(),queueSubmit=element(),waiting=element(),waitingText=element(),waitingCancel=element(),detailsToggle=element(),liveAction=element(),liveLabel=element(),liveFrame=element();
const document={createElement:element,getElementById(){return queueSubmit}};
const revokedURLs=[];URL.createObjectURL=()=>'blob:stub';URL.revokeObjectURL=url=>revokedURLs.push(url);
let snapshot,active='agent-1',historyAtBeginning=false,promptNotice='',waitingSummary,waitingRunning=false,waitingQueued=0,waitingFrame=0;
const drafts={'main':'main draft','agent-1':'worker draft'},cleared={'agent-1':5},queueExpanded={'agent-1':true},queueScroll={'agent-1':10},activityDetails={'agent-1':true},spinnerFrames=['x'];
const ansiHTML=x=>x,escapeHTML=x=>x,waitingDetails=()=>'',renderLatestPrompt=()=>{},renderQueue=()=>{};
const attachments=element(),imagesByAgent=new Map([['agent-1',[{file:{name:'draft.png'},url:'blob:test'}]]]);
let shownInteraction;
function renderInteractions(items){shownInteraction=items[0]}
` + strings.Join(functions, "\n") + `
const main={id:'main',name:'main',lines:['main transcript']},worker={id:'agent-1',name:'worker',status:'closing',lines:['worker transcript']};
snapshot={runtime:{agents:[{id:'main'},{id:'agent-1',status:'closing',active_task_id:'request-1'}],interactions:[]},presentation:{active:'agent-1',views:[main,worker]}};
render();
assert.equal(active,'agent-1');assert.equal(tabs.children.length,2);assert.match(tabs.children[1].textContent,/closing/);assert.match(waitingText.textContent,/Cancellation pending/);assert.equal(waitingCancel.hidden,true);
command.dataset.agent='agent-1';command.children=['pending dialog'];input.value='unsent worker text';
snapshot.runtime.agents=[{id:'main'}];snapshot.runtime.interactions=[];
render();
assert.equal(active,'main');assert.equal(imagesByAgent.size,0);assert.equal(attachments.children.length,0);assert.equal(input.value,'main draft');assert.equal(tabs.children.length,1);assert.equal(out.innerHTML,'main transcript');assert.equal(command.children.length,0);assert.equal(shownInteraction,undefined);assert.deepEqual(revokedURLs,['blob:test']);
for(const cache of [drafts,cleared,queueExpanded,queueScroll,activityDetails])assert.equal('agent-1' in cache,false);
main.lines=['first edit details','second edit details','answer'];
main.compact_rows=[{index:1,label:'Edited b.go'},{index:2}];
main.live_action='Reading next.go';main.status='running';
render();
assert.match(out.innerHTML,/▸ Edited<\/span> b.go<\/span><\/span>\nanswer$/);assert.match(liveLabel.innerHTML,/▸ Reading<\/span> next.go$/);assert.equal(detailsToggle.hidden,false);
assert.equal(detailsToggle.textContent,'ctrl+o details');
activityDetails.main=true;render();
assert.equal(out.innerHTML,main.lines.join('\n'));assert.equal(detailsToggle.textContent,'ctrl+o collapse');assert.equal(input.value,'main draft');
activityDetails.main=false;main.live_action='';render();
assert.equal(detailsToggle.hidden,true); // The last line is an answer.
main.compact_rows=[{index:1,label:'Shell · git diff',tone:'shell'}];render();
assert.equal(detailsToggle.hidden,false);assert.equal(out.children[out.children.length-1],detailsToggle);
main.compact_rows=[{index:0,label:'Parallel (3 calls)',tone:'tool'},{index:1,label:'Read a.go, b.go',tone:'tool',sub_action:true}];render();
assert.match(out.innerHTML,/  ▸ Parallel<\/span> \(3 calls\)<\/span><\/span>\n.*   └─ Read<\/span> a.go, b.go<\/span><\/span>$/);
assert.equal(detailsToggle.hidden,false);assert.equal(out.children[out.children.length-1],detailsToggle);
main.compact_rows.push({index:2});
main.status='completed';main.live_action='';render();assert.equal(detailsToggle.hidden,true);
cleared.main=2;activityDetails.main=false;render();assert.equal(out.innerHTML,'answer');
// Consecutive sub-actions: only the final child gets └─, next parent resets.
cleared.main=0;main.lines=['p','sub a','sub b','next'];
main.compact_rows=[{index:0,label:'Parallel (3 calls)',tone:'tool'},{index:1,label:'Read a.go',tone:'tool',sub_action:true},{index:2,label:'List .',tone:'tool',sub_action:true},{index:3,label:'Read next.go',tone:'tool'}];
render();
assert.match(out.innerHTML,/   ├─ Read<\/span> a\.go<\/span><\/span>\n.*   └─ List<\/span> \.<\/span><\/span>\n.*  ▸ Read<\/span> next\.go<\/span><\/span>$/);
// A failed final child is an unlabelled plain tree line and still ends the tree.
main.lines=['p','sub a','  └─ ✗ Read missing.go (0s)','after'];
main.compact_rows=[{index:0,label:'Parallel (2 calls)',tone:'tool'},{index:1,label:'Read a.go',tone:'tool',sub_action:true},{index:2},{index:3,label:'Read after.go',tone:'tool'}];
render();
assert.match(out.innerHTML,/   ├─ Read<\/span> a\.go<\/span><\/span>\n.*  └─ ✗ Read missing\.go \(0s\)\n.*  ▸ Read<\/span> after\.go<\/span><\/span>$/);
// Keep the saved selection on an initial connection when that agent is live.
active='';snapshot.runtime.agents=[{id:'main'},{id:'agent-2'}];snapshot.presentation.active='agent-2';snapshot.presentation.views=[main,{id:'agent-2',lines:[]}];render();assert.equal(active,'agent-2');
`
	if output, err := exec.Command(node, "-e", harness).CombinedOutput(); err != nil {
		t.Fatalf("browser close render: %v\n%s", err, output)
	}
}
