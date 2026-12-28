'use strict';
const $ = id => document.getElementById(id);
const icon = name => '<svg aria-hidden="true"><use href="#'+name+'"/></svg>';
const esc = s => String(s ?? '').replace(/[&<>"']/g, ch => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[ch]));
const token = location.hash.slice(1) || sessionStorage.getItem('caskern');
if (location.hash) {
  sessionStorage.setItem('caskern',token);
  history.replaceState(null,'',location.pathname);
}
let state = {containers:[],images:[]};
let page = 'containers', filter = 'all', timer, sequence=0, logTarget='', busy=false, lastView='';
const modal = $('modal');

async function request(path, data) {
  const options = {headers:{Authorization:'Bearer '+token}};
  if (data) {
    options.method='POST';
    options.headers['Content-Type']='application/json';
    options.body=JSON.stringify(data);
  }
  const res=await fetch('/api/'+path,options);
  const result=await res.json();
  if (!res.ok) throw new Error(result.error || '操作失败');
  return result;
}
function toast(message) {
  clearTimeout(timer);
  $('notice').textContent=message;
  $('notice').hidden=false;
  timer=setTimeout(()=>{$('notice').hidden=true},3200);
}
function action(kind,symbol,label,target,cls='') {
  return '<button class="iconBtn '+cls+'" title="'+label+'" aria-label="'+label+'" data-action="'+kind+'" data-target="'+esc(target)+'">'+icon(symbol)+'</button>';
}
function date(iso) {
  return new Date(iso).toLocaleString('zh-CN',{month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',hour12:false});
}
function imageRow(im) {
  return '<article class="row imageRow">'+
    '<div class="rowName">'+icon('layers')+'<div><strong title="'+esc(im.name)+'">'+esc(im.name)+'</strong></div></div>'+
    '<div class="mono">'+esc(im.id)+'</div><div>'+ (im.size/1048576).toFixed(1)+' MiB</div>'+
    '<div class="cellTime">'+date(im.created)+'</div><div class="actions">'+
    action('run','play','运行镜像',im.name)+action('rmi','trash','删除镜像',im.name,'danger')+'</div></article>';
}
function containerRow(c) {
  const active=c.status==='running', failed=!active && (c.error || c.exitCode);
  const status=active?'运行中':failed?'已退出'+(c.exitCode?' · '+c.exitCode:''):'已停止';
  return '<article class="row">'+
    '<div class="rowName">'+icon('cube')+'<div><strong title="'+esc(c.name)+'">'+esc(c.name)+'</strong><small>'+esc(c.id)+'</small></div></div>'+
    '<div class="ellipsis" title="'+esc(c.image)+'">'+esc(c.image)+'</div>'+
    '<div class="badge '+(active?'running':failed?'error':'')+'">'+esc(status)+'</div>'+
    '<div class="cellTime">'+date(c.created)+'</div><div class="actions">'+
    (active?action('stop','stop','停止',c.name):action('start','play','启动',c.name))+
    action('logs','log','查看日志',c.name)+
    (active?'<button class="iconBtn" title="停止后可删除" aria-label="停止后可删除" disabled>'+icon('trash')+'</button>':action('rm','trash','删除容器',c.name,'danger'))+
    '</div></article>';
}
function empty(filtered) {
  if (filtered) return '<div class="empty">'+icon('searchIcon')+'<strong>没有匹配的结果</strong><button data-action="clear">清除筛选</button></div>';
  const containers=page==='containers';
  return '<div class="empty"><img src="mark.svg" alt=""><strong>'+(containers?'还没有容器':'还没有镜像')+
    '</strong><p>'+(containers?'用内置镜像启动第一个容器，无需联网。':'从 Docker Hub 或 GHCR 拉取公开镜像。')+'</p>'+
    (containers?'<button data-action="demo">'+icon('play')+'启动示例容器</button>':'<button data-action="pull">'+icon('download')+'拉取镜像</button>')+'</div>';
}
function render() {
  const containers=page==='containers';
  const n=state.containers.filter(c=>c.status==='running').length;
  $('running').textContent=n;
  $('stopped').textContent=state.containers.length-n;
  $('imageCount').textContent=state.images.length;
  $('heading').textContent=containers?'容器概览':'镜像概览';
  document.title='Caskern · '+(containers?'容器':'镜像');
  $('filters').hidden=!containers;
  $('imageTitle').hidden=containers;
  $('search').placeholder=containers?'搜索容器或镜像':'搜索镜像或 ID';
  $('create').innerHTML=containers?icon('plus')+'新建容器':icon('download')+'拉取镜像';
  document.querySelectorAll('[data-page]').forEach(b=>{
    b.classList.toggle('active',b.dataset.page===page);
    b.setAttribute('aria-pressed',b.dataset.page===page);
  });
  document.querySelectorAll('[data-filter]').forEach(b=>{
    b.classList.toggle('selected',b.dataset.filter===filter);
    b.setAttribute('aria-pressed',b.dataset.filter===filter);
  });
  const query=$('search').value.toLowerCase().trim();
  const items=state[page].filter(item=>{
    if (containers && filter!=='all' && (filter==='running')!==(item.status==='running')) return false;
    return [item.name,item.id,item.image].some(v=>v && v.toLowerCase().includes(query));
  });
  const labels=containers?['名称 / ID','镜像','状态','创建时间','操作']:['镜像名称','镜像 ID','大小','创建时间','操作'];
  const columns='<div class="columns '+(containers?'':'imageRow')+'">'+labels.map((s,i)=>'<span class="'+(i===3?'cellTime':'')+'">'+s+'</span>').join('')+'</div>';
  const html=items.length?columns+items.map(containers?containerRow:imageRow).join(''):empty(query || filter!=='all');
  if (lastView!==html) {
    $('panel').innerHTML=html;
    lastView=html;
  }
}
function switchTo(next) {
  page=next;
  filter='all';
  $('search').value='';
  render();
}
async function refresh() {
  const current=++sequence;
  try {
    const result=await request('state');
    if (current!==sequence) return;
    state=result;
    document.querySelector('.health').classList.add('ready');
    $('online').textContent='引擎在线';
    $('version').textContent=state.version;
    $('platform').textContent='本地引擎 · linux/'+state.arch;
    render();
  } catch (error) {
    if (current!==sequence) return;
    document.querySelector('.health').classList.remove('ready');
    $('online').textContent='连接断开';
    lastView='';
    $('panel').innerHTML='<div class="empty"><strong>无法连接本地引擎</strong><p>'+esc(token && error.message!=='Failed to fetch'?error.message:'请使用 caskern ui 输出的完整链接打开控制台。')+'</p></div>';
  }
}
function openDialog(title,fields,submit,handler,danger=false) {
  modal.className='';
  $('modalTitle').textContent=title;
  $('fields').innerHTML=fields;
  $('submit').hidden=!submit;
  $('submit').textContent=submit;
  $('submit').classList.toggle('remove',danger);
  $('cancel').textContent=submit?'取消':'关闭';
  $('failure').hidden=true;
  $('form').onsubmit=async event=>{
    event.preventDefault();
    if (!handler || busy) return;
    busy=true;
    $('submit').disabled=true;
    $('submit').textContent='处理中…';
    $('failure').hidden=true;
    $('cancel').disabled=$('dismiss').disabled=true;
    try {
      await handler();
      modal.close();
    } catch(err) {
      $('failure').textContent=err.message;
      $('failure').hidden=false;
    } finally {
      busy=false;
      $('cancel').disabled=$('dismiss').disabled=$('submit').disabled=false;
      $('submit').textContent=submit;
      await refresh();
    }
  };
  modal.showModal();
}
function runDialog(image) {
  if (!state.images.length) {pullDialog();return}
  const options=state.images.map(im=>'<option value="'+esc(im.name)+'">'+esc(im.name)+'</option>').join('');
  openDialog('新建容器',
    '<label>本地镜像<select id="ref">'+options+'</select></label>'+
    '<label>容器名称<input id="name" placeholder="留空自动生成" maxlength="63" autocomplete="off"></label>'+
    '<label>命令与参数<input id="args" placeholder="使用镜像默认命令" autocomplete="off" spellcheck="false"><small id="commandHint"></small></label>'+
    '<details><summary>资源与环境变量</summary><div class="pair">'+
    '<label>内存上限 (MiB)<input id="memory" type="number" min="8" max="1048576" placeholder="不限制"></label>'+
    '<label>进程上限<input id="pids" type="number" min="1" max="1048576" placeholder="不限制"></label></div>'+
    '<label>环境变量<textarea id="env" rows="3" placeholder="每行一个 KEY=value"></textarea></label></details>'+
    '<p class="hint">在后台运行，网络隔离。仅运行可信镜像。</p>',
    '启动容器',async()=>{
      const args=splitArgs($('args').value);
      const env=$('env').value.split('\n').filter(line=>line.trim());
      await request('run',{image:$('ref').value,name:$('name').value.trim(),args,env,memory:Number($('memory').value),pids:Number($('pids').value)});
      switchTo('containers');toast('容器已创建');
    });
  if (image) $('ref').value=image;
  $('ref').onchange=()=>{
    const demo=$('ref').value==='caskern/hello:latest';
    $('args').value=demo?'--watch':'';
    $('commandHint').textContent=demo?'使用 --watch 持续运行，留空则输出问候后退出。':'参数以空格分隔，可使用引号，例如 sh -c "echo hello"。';
  };
  $('ref').onchange();
}
// Parse a small quoted argv syntax without ever invoking a host shell.
function splitArgs(line) {
  const result=[];
  let quote='',arg='',active=false,slash=false;
  for (const ch of line) {
    if (slash) {arg+=ch;slash=false;continue}
    if (ch==='\\' && quote!=="'") {slash=active=true;continue}
    if (quote) {if (ch===quote) quote='';else arg+=ch;continue}
    if (ch==='"'||ch==="'") {quote=ch;active=true;continue}
    if (/\s/.test(ch)) {if (active) result.push(arg);arg='';active=false;continue}
    arg+=ch;active=true;
  }
  if (quote || slash) throw new Error('请补全引号或转义字符');
  if (active) result.push(arg);
  return result;
}
function pullDialog() {
  openDialog('拉取镜像','<label>镜像名称<input id="ref" autofocus required placeholder="例如 alpine:3.21" spellcheck="false" autocomplete="off"></label>'+
   '<p class="hint">支持 Docker Hub 和 ghcr.io 的公开镜像。未指定标签时使用 latest。本地同名镜像会直接复用。</p>',
   '拉取镜像',async()=>{
     await request('pull',{image:$('ref').value.trim()});
     switchTo('images');toast('镜像已就绪');
   });
}
async function loadLogs() {
  const name=logTarget;
  if (!name || !$('output')) return;
  const result=await request('logs?name='+encodeURIComponent(name));
  if (logTarget!==name || !$('output')) return;
  const output=$('output');
  const bottom=output.scrollTop+output.clientHeight>=output.scrollHeight-10;
  output.textContent=result.text || '暂无日志';
  if (bottom) output.scrollTop=output.scrollHeight;
}
async function logs(name) {
  const c=state.containers.find(c=>c.name===name);
  if (!c) return;
  logTarget=name;
  openDialog(name+' · 日志','<p class="hint">'+esc(c.image)+' · '+esc(c.command.join(' '))+'</p>'+
    (c.error?'<p class="hint">'+esc(c.error)+'</p>':'')+
    '<pre id="output">正在读取…</pre><p class="hint">显示最近 128 KiB，自动刷新。</p>','');
  modal.className='logs';
  await loadLogs();
}
$('panel').onclick=async event=>{
  const button=event.target.closest('[data-action]');
  if (!button || busy) return;
  const {action:kind,target}=button.dataset;
  if (kind==='clear') return switchTo(page);
  if (kind==='run') return runDialog(target);
  if (kind==='pull') return pullDialog();
  if (kind==='rm'||kind==='rmi') {
    const isImage=kind==='rmi';
    const title=isImage?'删除镜像':'删除容器';
    return openDialog(title,'<p class="hint">确认删除 <strong>'+esc(target)+'</strong>？'+
      (isImage?'本地镜像文件将被移除。':'可写层和日志将一起删除，无法恢复。')+'</p>',title,
      async()=>{await request(kind,isImage?{image:target}:{name:target});toast('已删除 '+target)},true);
  }
  try {
    if (kind==='logs') return await logs(target);
    button.disabled=true;
    if (kind==='demo') {
      await request('run',{image:'caskern/hello',name:'hello-caskern',args:['--watch']});
      toast('示例已启动，可在日志中查看输出');
    } else {
      await request(kind,{name:target});
      toast(target+(kind==='start'?' 已启动':' 已停止'));
    }
  } catch(err) {toast(err.message)}
  finally {button.disabled=false;await refresh()}
};
document.querySelectorAll('[data-page]').forEach(b=>b.onclick=()=>switchTo(b.dataset.page));
document.querySelectorAll('[data-filter]').forEach(b=>b.onclick=()=>{filter=b.dataset.filter;render()});
$('search').oninput=render;
$('create').onclick=()=>page==='containers'?runDialog():pullDialog();
$('reload').onclick=async()=>{
  $('reload').classList.add('spin');
  setTimeout(()=>$('reload').classList.remove('spin'),550);
  await refresh();
};
$('dismiss').onclick=$('cancel').onclick=()=>modal.close();
modal.onclose=()=>{logTarget=''};
modal.oncancel=e=>{if (busy) e.preventDefault()};
refresh();
setInterval(()=>{
  if (document.hidden) return;
  refresh();
  if (logTarget) loadLogs().catch(()=>{});
},3000);
