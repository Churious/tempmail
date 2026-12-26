const TOKEN_KEY='tempmail-admin-token',MAILBOX_KEY='tempmail-mailboxes-v2';
const view=document.getElementById('view');
const $=selector=>view.querySelector(selector);
const esc=value=>String(value??'').replace(/[&<>'"]/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;',"'":'&#39;','"':'&quot;'}[c]));
let pollTimer=null;

const ERRORS={
  'too many requests':'시도가 너무 많습니다. 잠시 뒤 다시 시도하세요.',
  'mailbox limit reached':'서버의 메일함 개수가 한도에 도달했습니다.',
  'enter a domain such as example.com':'도메인 형식이 올바르지 않습니다. example.com처럼 입력하세요.',
  'domain already added':'이미 추가한 도메인입니다.',
  'invalid password':'비밀번호가 맞지 않습니다.',
  'password must be 8-72 bytes':'비밀번호는 8자 이상, 72바이트 이하로 입력하세요.',
  'admin password is already set':'관리자 비밀번호가 이미 설정되어 있습니다. 새로고침한 뒤 로그인하세요.',
  'ip must be a public IP address':'공인 IP 주소를 입력하세요. 192.168.x.x 같은 내부 주소는 쓸 수 없습니다.',
  'public IP is unknown':'서버 공인 IP를 먼저 입력하세요.',
  'domain is set by the DOMAIN environment variable':'DOMAIN 환경변수로 지정한 도메인입니다. 환경변수에서 지운 뒤 삭제하세요.'
};
const PROVIDERS={
  cloudflare:['Cloudflare','A 레코드의 프록시 상태를 반드시 “DNS 전용”(회색 구름)으로 두세요. 주황색 구름이면 메일이 도착하지 않습니다.'],
  route53:['Amazon Route 53','이름이 @인 레코드는 레코드 이름을 비워 두세요. MX는 우선순위와 값을 한 칸에 “10 메일서버” 형태로 입력합니다.'],
  gabia:['가비아','DNS 관리 화면의 레코드 설정에서 추가하세요. MX 값 끝에 마침표(.)를 요구하면 붙여서 입력합니다.'],
  cafe24:['카페24','도메인의 DNS 관리에서 A 레코드와 MX 레코드를 각각 추가하세요.'],
  godaddy:['GoDaddy','도메인의 DNS 레코드 화면에서 “새 레코드 추가”로 등록하세요.'],
  namecheap:['Namecheap','MX는 Advanced DNS의 Mail Settings를 “Custom MX”로 바꾼 뒤 입력하세요.']
};

function toast(message){const t=document.getElementById('toast');t.textContent=message;t.hidden=false;clearTimeout(toast.timer);toast.timer=setTimeout(()=>t.hidden=true,2000)}
async function api(path,method='GET',body){
  const headers={'Content-Type':'application/json'},token=sessionStorage.getItem(TOKEN_KEY);
  if(token)headers.Authorization='Bearer '+token;
  let response;
  try{response=await fetch('/api/v1'+path,{method,headers,body:body?JSON.stringify(body):undefined})}catch{throw new Error('서버에 연결하지 못했습니다.')}
  const data=await response.json().catch(()=>({}));
  if(!response.ok){const error=new Error(ERRORS[data.error]||data.error||'요청에 실패했습니다.');error.status=response.status;throw error}
  return data;
}
// Expired admin sessions return to the login screen from anywhere.
function handle(error,target){if(error.status===401&&sessionStorage.getItem(TOKEN_KEY)){sessionStorage.removeItem(TOKEN_KEY);start();return}if(target)target.textContent=error.message;else toast(error.message)}
async function busy(button,label,work){const before=button.textContent;button.disabled=true;button.textContent=label;try{await work()}finally{button.disabled=false;button.textContent=before}}
async function copy(text){
  try{await navigator.clipboard.writeText(text)}
  catch{ // The clipboard API is unavailable on plain http://IP pages.
    const area=document.createElement('textarea');area.value=text;area.style.position='fixed';area.style.opacity='0';document.body.append(area);area.select();
    const copied=document.execCommand('copy');area.remove();if(!copied){toast('복사하지 못했습니다. 직접 선택해 복사하세요.');return}
  }
  toast('복사했습니다.');
}

async function start(){
  clearTimeout(pollTimer);
  try{
    const setup=await api('/setup');
    document.getElementById('inboxLink').hidden=!setup.domains.length;
    if(!setup.admin_configured)return renderPassword(true,setup);
    if(!sessionStorage.getItem(TOKEN_KEY))return renderPassword(false,setup);
    await openCurrent();
  }catch(error){handle(error)}
}
async function openCurrent(){clearTimeout(pollTimer);const domain=decodeURIComponent(location.hash.slice(1));if(domain)await renderDomain(domain);else await renderList()}

function renderPassword(first,setup){
  view.innerHTML=`<div class="stack"><div><h1>${first?'임시 메일 서버 설정':'관리자 로그인'}</h1><p class="muted">${first?(setup.domains.length?'도메인을 관리할 때 쓸 비밀번호를 정하세요.':'도메인을 입력하면 등록할 DNS 레코드를 알려드리고, 제대로 연결됐는지 확인해 드립니다.'):'도메인을 추가하거나 바꾸려면 로그인하세요.'}</p></div>
  <form>${first&&!setup.domains.length?'<div class="group"><label for="domain">메일을 받을 도메인</label><input class="field mono" id="domain" placeholder="example.com" autocomplete="off" autocapitalize="none" spellcheck="false" required autofocus></div>':''}
  <div class="group"><label for="password">관리자 비밀번호</label><input class="field" id="password" type="password" ${first?'minlength="8" autocomplete="new-password"':'autocomplete="current-password"'} required>${first?'<p class="muted small" style="margin-top:6px">8자 이상. 도메인을 추가하거나 삭제할 때 필요합니다.</p>':''}</div>
  <p class="error group" role="alert"></p><button class="primary group">${first?'시작하기':'로그인'}</button></form></div>`;
  $('form').onsubmit=event=>{event.preventDefault();const domain=$('#domain')?.value,password=$('#password').value,error=$('.error');error.textContent='';busy($('form button'),'처리 중…',async()=>{
    try{
      const data=await api(first?'/admin/setup':'/admin/login','POST',{password});
      sessionStorage.setItem(TOKEN_KEY,data.token);
    }catch(e){error.textContent=e.message;return}
    if(!domain){await start();return}
    // The password is saved at this point, so a bad domain continues on the list screen.
    try{const added=await api('/admin/domains','POST',{domain});go(added.name)}catch(e){await renderList(domain,e.message)}
  })};
}
function go(domain){const hash='#'+encodeURIComponent(domain);if(location.hash===hash)openCurrent().catch(handle);else location.hash=hash}

function statusOf(d){return d.first_mail_at?['ok','메일 수신 확인됨']:d.dns_ok?['warn','수신 테스트 필요']:['warn','DNS 설정 필요']}
async function renderList(draft='',message=''){
  const domains=await api('/admin/domains');
  document.getElementById('inboxLink').hidden=!domains.length;
  view.innerHTML=`<div class="stack"><div><h1>도메인</h1><p class="muted">여러 개를 추가하고 메일함을 만들 때 골라 쓸 수 있습니다.</p></div>
  <form><label for="domain">도메인 추가</label><div class="row"><input class="field mono" id="domain" placeholder="example.com" autocomplete="off" autocapitalize="none" spellcheck="false" required value="${esc(draft)}"><button class="primary">추가</button></div><p class="error small" role="alert" style="margin-top:6px">${esc(message)}</p></form>
  ${domains.length?`<div class="list">${domains.map(d=>{const[cls,text]=statusOf(d);return `<button data-domain="${esc(d.name)}"><span class="mono">${esc(d.name)}</span><span class="small ${cls}">${text}</span></button>`}).join('')}</div>`:''}</div>`;
  view.querySelectorAll('[data-domain]').forEach(b=>b.onclick=()=>go(b.dataset.domain));
  $('form').onsubmit=event=>{event.preventDefault();const error=$('.error');error.textContent='';busy($('form button'),'추가 중…',async()=>{try{const added=await api('/admin/domains','POST',{domain:$('#domain').value});go(added.name)}catch(e){handle(e,error)}})};
}

async function renderDomain(name){
  view.innerHTML='<p class="muted">DNS 정보를 확인하는 중…</p>';
  let guide;
  try{guide=await api('/admin/domains/'+encodeURIComponent(name))}
  catch(error){if(error.status===404){history.replaceState(null,'',location.pathname);await renderList();return}throw error}
  if(decodeURIComponent(location.hash.slice(1))!==name)return;
  document.getElementById('inboxLink').hidden=false;
  const d=guide.domain,provider=PROVIDERS[guide.provider],isApex=guide.zone===d.name,alternative='tmp.'+d.name;
  const copyButton=text=>text?`<button class="copy" data-copy="${esc(text)}" title="눌러서 복사">${esc(text)}</button>`:'<span class="muted">IP를 먼저 입력하세요</span>';
  view.innerHTML=`<div class="stack"><div><button class="plain" id="back" style="padding-left:0">← 도메인 목록</button><h1 class="mono">${esc(d.name)}</h1><p class="small ${statusOf(d)[0]}" id="status">${statusOf(d)[1]}</p></div>
  ${guide.existing_mx.length&&!d.first_mail_at?`<div class="notice"><p><b>이 도메인은 이미 다른 메일 서비스를 쓰고 있습니다.</b></p><p>현재 MX: <span class="mono">${guide.existing_mx.map(esc).join(', ')}</span></p><p>아래처럼 MX를 바꾸면 기존 메일을 더 이상 받을 수 없습니다. 기존 메일을 계속 쓰려면 하위 도메인을 사용하세요.</p>${isApex?`<button id="useSub">${esc(alternative)} 사용하기</button>`:''}</div>`:''}
  <section class="step"><h2>1. DNS 레코드 등록</h2>
    <p>${provider?`<b>${provider[0]}</b>에서 `:'도메인을 구입했거나 네임서버를 연결한 곳에서 '}<span class="mono">${esc(guide.zone)}</span>의 DNS 설정을 열고 아래 두 레코드를 추가하세요. 값을 누르면 복사됩니다.</p>
    <div class="table"><table><thead><tr><th>종류</th><th>이름</th><th>값</th><th>우선순위</th></tr></thead><tbody>${guide.records.map(r=>`<tr><td>${r.type}</td><td>${copyButton(r.label)}</td><td>${copyButton(r.value)}</td><td>${r.priority??'<span class="muted">없음</span>'}</td></tr>`).join('')}</tbody></table></div>
    ${provider?`<p class="small">${provider[1]}</p>`:''}
    <form id="ipForm"><label for="ip">서버 공인 IP</label><div class="row"><input class="field mono" id="ip" value="${esc(guide.public_ip)}" placeholder="203.0.113.10" autocomplete="off"><button>저장</button></div><p class="muted small" style="margin-top:6px">${guide.public_ip?'자동으로 찾은 값이 이 서버의 IP와 다르면 고치세요.':'자동으로 찾지 못했습니다. 이 서버의 공인 IP를 입력하세요.'}</p><p class="error small" role="alert"></p></form>
  </section>
  <section class="step"><h2>2. 25번 포트 열기</h2><p>메일은 TCP 25번 포트로 들어옵니다. 서버 방화벽과 클라우드 보안 그룹에서 인바운드 25번을 허용하세요.</p><p class="muted small">집 인터넷이라면 공유기에서 25번 포트를 이 서버로 포워딩해야 합니다. 일부 통신사와 클라우드는 25번 포트를 따로 막아 두므로 해제를 요청해야 할 수 있습니다.</p></section>
  <section class="step"><div class="between"><h2>3. 연결 확인</h2><button class="primary" id="check">확인하기</button></div><p class="muted small">DNS는 보통 몇 분 안에 반영되지만 더 오래 걸릴 수도 있습니다.</p><div id="result" aria-live="polite"></div></section>
  <section class="step"><h2>4. 실제 메일 받아보기</h2><div id="mailTest" aria-live="polite"></div></section>
  <section class="step">${d.pinned?'<p class="muted small">DOMAIN 환경변수로 지정한 도메인이라 여기서 삭제할 수 없습니다.</p>':'<button class="danger" id="remove">도메인 삭제</button>'}</section></div>`;
  view.querySelectorAll('[data-copy]').forEach(b=>b.onclick=()=>copy(b.dataset.copy));
  $('#back').onclick=()=>{location.hash=''};
  if($('#useSub'))$('#useSub').onclick=async()=>{try{await api('/admin/domains','POST',{domain:alternative})}catch(e){if(e.status!==409){handle(e);return}}if(!d.pinned)await api('/admin/domains/'+encodeURIComponent(name),'DELETE').catch(handle);go(alternative)};
  $('#ipForm').onsubmit=event=>{event.preventDefault();busy($('#ipForm button'),'저장 중…',async()=>{try{await api('/admin/public-ip','PUT',{ip:$('#ip').value});await renderDomain(name);toast('IP를 저장했습니다.')}catch(e){handle(e,$('#ipForm .error'))}})};
  $('#check').onclick=()=>busy($('#check'),'확인 중…',async()=>{try{renderCheck(await api('/admin/domains/'+encodeURIComponent(name)+'/check','POST'),guide)}catch(e){handle(e)}});
  if($('#remove'))$('#remove').onclick=async()=>{if(!confirm(`${name}을(를) 삭제할까요?\n이 도메인으로 더 이상 메일을 받지 않습니다. 이미 받은 메일은 메일함이 만료될 때까지 남습니다.`))return;try{await api('/admin/domains/'+encodeURIComponent(name),'DELETE');location.hash=''}catch(e){handle(e)}};
  renderMailTest(d);
}

function renderCheck(result,guide){
  const[a,mx]=guide.records,found=r=>r.found.map(esc).join(', ');
  const failed='DNS 서버에 물어보지 못했습니다. 잠시 뒤 다시 확인하세요.';
  const missing='아직 레코드가 보이지 않습니다. 등록했다면 몇 분 뒤 다시 확인하세요.';
  const line=(cls,label,text)=>`<div class="check"><p><b class="${cls}">${label}</b></p><p class="small">${text}</p></div>`;
  const address={ok:['ok',`${a.type} 레코드 정상`,`${esc(a.name)} → ${esc(a.value)}`],missing:['bad',`${a.type} 레코드 없음`,missing],wrong:['bad',`${a.type} 레코드 값이 다름`,`현재 ${found(result.address)}로 연결됩니다. ${esc(a.value)}로 바꾸세요.${guide.provider==='cloudflare'?' Cloudflare 프록시(주황색 구름)가 켜져 있으면 꺼야 합니다.':''}`],error:['warn',`${a.type} 레코드 확인 실패`,failed]}[result.address.status];
  const mail={ok:['ok','MX 레코드 정상',`${esc(mx.name)} → ${found(result.mx)}`],missing:['bad','MX 레코드 없음',missing],wrong:['bad','MX 레코드 값이 다름',`현재 ${found(result.mx)}로 연결됩니다. ${esc(mx.value)}로 바꾸세요.`],conflict:['bad','다른 MX 레코드가 남아 있음',`현재 ${found(result.mx)}가 함께 등록되어 있어 메일이 다른 서버로 갈 수 있습니다. ${esc(mx.value)}만 남기세요.`],error:['warn','MX 레코드 확인 실패',failed]}[result.mx.status];
  const smtp={ok:['ok','25번 포트 응답 확인','공인 IP로 접속했을 때 메일 서버가 응답합니다.'],unreachable:['warn','25번 포트를 확인하지 못함','서버가 자기 공인 IP로 접속하지 못했습니다. 포트가 막혔거나, 공유기가 내부에서의 접속을 지원하지 않는 경우입니다. 아래에서 실제 메일로 확인하세요.'],stopped:['bad','메일 서버가 실행되지 않음','25번 포트를 다른 프로그램이 쓰고 있는지 확인하고 서버 로그를 살펴보세요.']}[result.smtp];
  $('#result').innerHTML=line(...address)+line(...mail)+line(...smtp);
  if(!result.first_mail_at){const s=statusOf(result);$('#status').className='small '+s[0];$('#status').textContent=s[1]}
}

function renderMailTest(d){
  const box=$('#mailTest');
  if(d.first_mail_at){box.innerHTML='<p class="ok"><b>메일이 정상적으로 도착했습니다. 설정이 끝났습니다.</b></p><p style="margin-top:12px"><a href="/">받은편지함 열기</a></p>';return}
  box.innerHTML='<p>테스트 주소를 만들고 Gmail 같은 외부 메일에서 한 통 보내 보세요. 도착하면 설정이 끝난 것입니다.</p><button id="makeTest" style="margin-top:12px">테스트 주소 만들기</button>';
  $('#makeTest').onclick=()=>busy($('#makeTest'),'만드는 중…',async()=>{try{
    const data=await api('/mailboxes','POST',{domain:d.name,retention:'1h'});
    saveMailbox(data);
    box.innerHTML=`<p>이 주소로 메일을 보내세요. 1시간 동안 쓸 수 있습니다.</p><p style="margin-top:8px"><button class="copy" title="눌러서 복사">${esc(data.address)}</button></p><p class="muted small" style="margin-top:8px">메일을 기다리는 중입니다. 도착하면 이 화면이 바뀝니다.</p>`;
    box.querySelector('.copy').onclick=()=>copy(data.address);
    waitForMail(d.name);
  }catch(e){handle(e)}});
}
// Shares the mailbox with the inbox page, which reads the same storage key.
function saveMailbox(data){let saved;try{saved=JSON.parse(localStorage.getItem(MAILBOX_KEY)||'null')}catch{}const mailboxes=Array.isArray(saved?.mailboxes)?saved.mailboxes:[];mailboxes.unshift({token:data.token,address:data.address,expiresAt:data.expires_at||'',isPreserved:data.is_preserved});localStorage.setItem(MAILBOX_KEY,JSON.stringify({mailboxes,selectedAddress:data.address}))}
function waitForMail(name){clearTimeout(pollTimer);pollTimer=setTimeout(async()=>{
  try{const d=(await api('/admin/domains')).find(item=>item.name===name);if(decodeURIComponent(location.hash.slice(1))!==name)return;if(d?.first_mail_at){renderMailTest(d);$('#status').className='small ok';$('#status').textContent=statusOf(d)[1];return}}
  catch(error){if(error.status===401){handle(error);return}}
  waitForMail(name);
},3000)}

try{document.documentElement.classList.toggle('light',JSON.parse(localStorage.getItem('tempmail-settings-v1')||'{}').theme==='light')}catch{}
window.onhashchange=()=>{if(sessionStorage.getItem(TOKEN_KEY))openCurrent().catch(handle)};
start();
