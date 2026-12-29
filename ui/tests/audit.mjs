import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { ref, reactive, computed, watch, createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import ts from 'typescript'

// UI race regression suite transplanted from the friend-Codex package and
// adapted to fix2's implementations (editSessionSeq/editDetailLoading,
// double sequence guards in NodeDetailDrawer, backend-driven machine keys
// in Config, three-way traffic split). It executes the components' own
// setup code with controlled API promises; bindings track production
// identifiers, so a failure means either a real race regressed or the
// binding needs re-pointing after a refactor.

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8').replaceAll('\r\n', '\n')
function block(source, from, until) {
  const start = source.indexOf(from)
  const end = source.indexOf(until, start)
  assert.ok(start >= 0 && end > start, from)
  return source.slice(start, end)
}
// Execute the component's own setup functions with controlled API promises.
function setup(code, names, api = {}) {
  const deps = { ref, reactive, computed, watch, ...api }
  const js = ts.transpile(code, {target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext})
  return Function(...Object.keys(deps), js + '\nreturn {' + names + '}')(...Object.values(deps))
}

test('08 editor blocks premature saves and ignores stale detail', async () => {
  const s = src('pages/Sources.vue')
  assert.match(s, /v-model="editForm\.content"[\s\S]*?:disabled="editDetailLoading \|\| editLoading"/)
  const waiting = {}, writes = []
  const e = setup(block(s,'const editDialogVisible','// ── fetch') + block(s,'function closeEdit','const headers'),
    'editForm,openEdit,submitEdit,editDialogVisible', {
      getSource: id => new Promise(resolve => { waiting[id] = resolve }),
      updateSource: (...args) => writes.push(args), notify() {}, fetchSources() {}
    })
  const a = e.openEdit({id:'a',type:'subscribe',identifier:'a',info:'',priority:0})
  await e.submitEdit()
  assert.equal(writes.length,0)
  e.editDialogVisible.value = false
  const b = e.openEdit({id:'b',type:'subscribe',identifier:'b',info:'',priority:0})
  waiting.b({data:{content:'B'}})
  await b
  e.editForm.content = 'edited'
  waiting.a({data:{content:'A'}})
  await a
  await e.submitEdit()
  assert.deepEqual([writes.length,writes[0][0],writes[0][1].content],[1,'b','edited'])
})

test('Sources editor submits only fields changed from the loaded detail baseline', async () => {
  const s = src('pages/Sources.vue')
  async function scenario(detail, change) {
    const writes = []
    const e = setup(block(s,'const editDialogVisible','// ── fetch') + block(s,'function closeEdit','const headers'),
      'editForm,openEdit,submitEdit', {
        getSource: async () => ({data: detail}),
        updateSource: (...args) => writes.push(args),
        notify() {}, fetchSources() {}, errMsg: String,
      })
    await e.openEdit({id:'a',type:'subscribe',identifier:'a',info:'old',priority:0})
    change(e.editForm)
    await e.submitEdit()
    return writes[0][1]
  }
  assert.deepEqual(await scenario(
    {identifier:'a',info:'old',content:'x',priority:0,type:'subscribe'},
    form => { form.info = 'new' },
  ), {info:'new'})
  assert.deepEqual(await scenario(
    {identifier:'a',info:'old',content:'x',priority:1,type:'subscribe'},
    form => { form.priority = 0 },
  ), {priority:0})
  assert.deepEqual(await scenario(
    {identifier:'a',info:'old',content:'x',priority:0,type:'subscribe'},
    form => { form.identifier = 'changed' },
  ), {identifier:'changed'})
})

test('15 all server pages display all 20 rows', async () => {
  registerHooks({load(url,context,next) {
    if(url.endsWith('.css')) return {format:'module',source:'',shortCircuit:true}
    return next(url,context)
  }})
  const {createVuetify} = await import('vuetify')
  const {VDataTable} = await import('vuetify/components/VDataTable')
  for (const [name,count] of [['Sources',1],['Sponsors',1],['Logs',2]]) {
    const tables = src('pages/'+name+'.vue').match(/<v-data-table\b[^>]*>/g).filter(t=>!t.includes('previewNodes'))
    assert.equal(tables.length,count)
    for(const table of tables) {
      const itemsPerPage = Number(table.match(/:items-per-page="(-?\d+)"/)?.[1] ?? 10)
      const items = Array.from({length:20},(_,id)=>({id:'auditrow'+id}))
      const app = createSSRApp({render:()=>h(VDataTable,{headers:[{title:'ID',key:'id'}],items,itemsPerPage,hideDefaultFooter:true})})
      app.use(createVuetify({ssr:true}))
      assert.equal((await renderToString(app)).match(/>auditrow\d+</g)?.length,20)
    }
  }
})

for (const kind of ['Initial','Deep']) test('16 latest page and tag win: '+kind, async () => {
  const s = src('components/NodeDetailDrawer.vue')
  const wait = {}
  const api = (_,p)=>new Promise(resolve=>{ wait[p.tag]=()=>resolve({data:{data:[p.tag],pagination:{total:p.page}}}) })
  const k = kind.toLowerCase()
  const fields = [k+'TagFilter', k+'Checks', k+'Total', k+'Page', 'load'+kind+'Checks']
  const d = setup(block(s,'const initialChecks','watch('), fields.join(','), {
    props:{nodeId:'n'}, ['get'+kind+'Checks']:api,
    getNode: async () => ({data:{}}), detail: ref(null), loadingDetail: ref(false),
    notify() {}, errMsg: e => String(e),
  })
  const [tag,data,total,page,load] = fields.map(f=>d[f])
  tag.value='A'
  const a=load(1)
  tag.value='B'
  const b=load(2)
  wait.B()
  await b
  wait.A()
  await a
  assert.deepEqual([data.value[0],total.value,page.value],['B',2,2])
})

test('17 IPv6 and userinfo round trip',()=>{
  const {rawToShareUri} = setup(src('utils/share.ts').replaceAll('export function','function'),'rawToShareUri')
  for (const type of ['vless','trojan']) for (const server of ['2001:db8::1','[2001:db8::1]']) {
    const userinfo = 'a#b@/?%:'
    const field = type === 'vless' ? 'uuid' : 'password'
    const url = new URL(rawToShareUri({ type, server, port: 443, [field]: userinfo }))
    assert.deepEqual([url.hostname,url.port,decodeURIComponent(url.username)],['[2001:db8::1]','443',userinfo])
  }
})

test('18 disabled accounts and explicit zero quota',async()=>{
  const summary = ref({quota_daily:100,quota_total:100,probes_today:10})
  const accounts = ref([{id:'a',name:'a',enabled:true},{id:'b',name:'b',enabled:false}])
  const card = setup(block(src('components/CFQuotaCard.vue'),'const accounts','onMounted('),
    'loadWithRetry,rows,totalQuota',{
      onUnmounted:()=>{},defineExpose:()=>{},setInterval:()=>0,clearInterval:()=>{},
      getCFSummary:async()=>({data:summary.value}),getCFAccounts:async()=>({data:{data:accounts.value}}),
      getAccountUsage:async id=>{assert.equal(id,'a');return {data:{total_today:50}}}
    })
  const panel = setup(block(src('pages/CFPanel.vue'),'const quotaDaily','const probeOnBarPct'),
    'quotaTotal,poolUsagePct,probeSharePct',{summary,accounts,usageMap:ref({a:50,b:60}),accountsLoaded:ref(true),summaryLoaded:ref(true)})
  await card.loadWithRetry()
  assert.deepEqual([card.rows.value.length,card.rows.value[0].pct,panel.poolUsagePct.value],[1,50,50])
  summary.value.quota_total=0
  await card.loadWithRetry()
  assert.deepEqual([card.totalQuota.value,card.rows.value[0].pct,panel.quotaTotal.value,panel.poolUsagePct.value,panel.probeSharePct.value],[0,0,0,0,0])
})

test('F4 Config save shows warnings and retained edits together',async()=>{
  const s=src('pages/Config.vue')
  const code = block(s,'const HIDE_KEYS','const FALLBACK_OPTS') +
    block(s,'const DEFAULTS','function replaceConfig') +
    block(s,'function replaceConfig','async function loadConfig') +
    block(s,'const editableKeys','\n\n') + '\n' + block(s,'async function saveConfig','const configDocs')
  for (const retainEdits of [true,false]) {
    const localConfig=reactive({a:'1',b:'2'})
    const notifications=[]
    const {saveConfig}=setup(code,'saveConfig',{
      serverKeys:ref(['a','b','cf_exhausted_day','subscribe_token','extaccess_public_host']),
      loading:ref(false),saving:ref(false),validate:()=>true,configEtag:ref('v'),localConfig,
      notify:(message,color)=>{notifications.push({message,color})},
      updateConfig:async()=>{
        if(retainEdits) localConfig.b='editing'
        return {headers:{'x-paily-ignored-keys':'cf_exhausted_day'},data:{a:'0',b:'2'}}
      }})
    await saveConfig()
    assert.equal(notifications.length,1)
    assert.match(notifications[0].message,/cf_exhausted_day/)
    assert.equal(notifications[0].color,'warning')
    if(retainEdits) {
      assert.match(notifications[0].message,/新的未保存修改/)
      assert.equal(localConfig.b,'editing')
    } else {
      assert.doesNotMatch(notifications[0].message,/新的未保存修改/)
    }
  }
})


test('19 machine keys omitted from payload and in-flight edits retained',async()=>{
  const s=src('pages/Config.vue')
  const localConfig=reactive({a:'1',b:'2'})
  let payload, message
  const code = block(s,'const HIDE_KEYS','const FALLBACK_OPTS') +
    block(s,'const DEFAULTS','function replaceConfig') +
    block(s,'function replaceConfig','async function loadConfig') +
    block(s,'const editableKeys','\n\n') + '\n' + block(s,'async function saveConfig','const configDocs')
  const {saveConfig}=setup(code,'saveConfig',{
      serverKeys:ref(['a','b','cf_exhausted_day','subscribe_token','extaccess_public_host']),
      loading:ref(false),saving:ref(false),validate:()=>true,configEtag:ref('v'),localConfig,
      notify:m=>{message=m},updateConfig:async p=>{
        payload=p
        localConfig.b='editing'
        return {headers:{},data:{a:'0',b:'2'}}
      }})
  await saveConfig()
  assert.deepEqual(payload,{a:'1',b:'2'})
  assert.equal(localConfig.a,'0')
  assert.equal(localConfig.b,'editing')
  assert.match(message,/新的未保存修改/)
})

test('20/21 subscription usage preserves unknown sources separately',()=>{
  const traffic=ref({sources:[{priority:null,source_deleted:true,upload:30,download:0}]})
  const {trafficSplit}=setup(block(src('pages/Dashboard.vue'),'const trafficSplit','async function copyUrl'),'trafficSplit',{traffic})
  assert.equal(trafficSplit.value.unknownPct,100)
  assert.equal(trafficSplit.value.free,0)
  traffic.value.sources.push({priority:1,upload:25,download:10},{priority:0,upload:36,download:0})
  const v=trafficSplit.value
  assert.deepEqual([v.airport,v.free,v.unknown,v.airportPct+v.freePct+v.unknownPct],[35,36,30,100])
  const card=src('components/DashboardTraffic.vue')
  assert.match(card,/订阅用量增量/)
  assert.doesNotMatch(card,/trafficConfigured|实际流量统计/)
})

test('traffic split uses largest remainder with airport winning a tied remainder',()=>{
  const traffic=ref({sources:[
    {priority:1,upload:334,download:0},
    {priority:0,upload:332,download:0},
    {priority:null,upload:334,download:0},
  ]})
  const {trafficSplit}=setup(block(src('pages/Dashboard.vue'),'const trafficSplit','async function copyUrl'),'trafficSplit',{traffic})
  const v=trafficSplit.value
  // Shares are 33.4, 33.2, 33.4; airport and unknown tie at 0.4, so airport gets the one remaining point.
  assert.deepEqual([v.airportPct,v.freePct,v.unknownPct],[34,33,33])
  assert.equal(v.airportPct+v.freePct+v.unknownPct,100)
})

test('negative priority is unknown rather than free',()=>{
  const traffic=ref({sources:[{priority:-1,upload:7,download:0}]})
  const {trafficSplit}=setup(block(src('pages/Dashboard.vue'),'const trafficSplit','async function copyUrl'),'trafficSplit',{traffic})
  assert.equal(trafficSplit.value.free,0)
  assert.equal(trafficSplit.value.unknown,7)
})

test('traffic share formatter preserves small shares and allocated integer percentages',()=>{
  const traffic=ref({sources:[
    {priority:0,upload:999,download:0},
    {priority:null,upload:1,download:0},
  ]})
  const {trafficSplit}=setup(block(src('pages/Dashboard.vue'),'const trafficSplit','async function copyUrl'),'trafficSplit',{traffic})
  const v=trafficSplit.value
  assert.ok(v.unknownShare>0 && v.unknownShare<1)
  assert.equal(v.freePct,100)
  assert.equal(v.unknownPct,0)
  const card=src('components/DashboardTraffic.vue')
  const {formatTrafficShare}=setup(block(card,'function formatTrafficShare','\n'),'formatTrafficShare')
  assert.equal(formatTrafficShare(v.unknownShare,0),'<1%')
  assert.equal(formatTrafficShare(0,0),'0%')
  assert.equal(formatTrafficShare(33.4,34),'34%')
})

test('traffic split integer allocation handles a two point deficit and zero total',()=>{
  const traffic=ref({sources:[
    {priority:1,upload:339,download:0},
    {priority:0,upload:339,download:0},
    {priority:null,upload:322,download:0},
  ]})
  const {trafficSplit}=setup(block(src('pages/Dashboard.vue'),'const trafficSplit','async function copyUrl'),'trafficSplit',{traffic})
  const v=trafficSplit.value

  // shares are 33.9%, 33.9%, and 32.2%; floors sum to 98, so the two 0.9 remainders give one point each to airport and free.
  assert.deepEqual([v.airportPct,v.freePct,v.unknownPct],[34,34,32])

  traffic.value.sources=[]
  const empty=trafficSplit.value
  assert.deepEqual([empty.airportPct,empty.freePct,empty.unknownPct],[0,0,0])
  assert.equal(empty.hasData,false)
  assert.deepEqual([empty.airportShare,empty.freeShare,empty.unknownShare],[0,0,0])
})

test('F4 Config save reports machine keys and drops the affected local edit',async()=>{
  const s=src('pages/Config.vue')
  const code = block(s,'const HIDE_KEYS','const FALLBACK_OPTS') +
    block(s,'const DEFAULTS','function replaceConfig') +
    block(s,'function replaceConfig','async function loadConfig') +
    block(s,'const editableKeys','\n\n') + '\n' + block(s,'async function saveConfig','const configDocs')
  const localConfig=reactive({a:'1',b:'2'})
  const notifications=[]
  const {saveConfig}=setup(code,'saveConfig',{
    serverKeys:ref(['a','b','cf_exhausted_day','subscribe_token','extaccess_public_host']),
    loading:ref(false),saving:ref(false),validate:()=>true,configEtag:ref('v'),localConfig,
    notify:(message,color)=>{notifications.push({message,color})},
    updateConfig:async()=>{
      localConfig.b='editing'
      return {headers:{'x-paily-machine-keys':'b'},data:{a:'0',b:'2'}}
    }})
  await saveConfig()
  assert.equal(notifications.length,1)
  assert.match(notifications[0].message,/本地修改未保留/)
  assert.match(notifications[0].message,/b/)
  assert.equal(notifications[0].color,'warning')
  assert.equal(localConfig.b,'2')
  assert.equal(localConfig.a,'0')
})

test('getTrafficStats accepts only the subscription usage delta metric',async()=>{
  const code=block(src('api/traffic.ts'),'async function getTrafficStats','\n}') + '\n}'
  const response={data:{metric:'subscription_usage_delta'}}
  const {getTrafficStats}=setup(code,'getTrafficStats',{
    request:{get:async()=>response},
  })

  assert.equal(await getTrafficStats(),response)

  const legacyResponse={data:{metric:'legacy_total'}}
  const {getTrafficStats:getLegacyTrafficStats}=setup(code,'getTrafficStats',{
    request:{get:async()=>legacyResponse},
  })
  await assert.rejects(
    ()=>getLegacyTrafficStats(),
    /口径不匹配/,
  )
})

test('F3 CFPanel zero quota waits for both loads',async()=>{
  const source = src('pages/CFPanel.vue')
  const deferred = () => {
    let resolve, reject
    const promise = new Promise((res,rej)=>{resolve=res;reject=rej})
    return {promise,resolve,reject}
  }
  const accountRequests = []
  const summaryRequests = []
  const notices = []
  const panel = setup([
    block(source,'const accounts = ref','// 账号的完整字段'),
    block(source,'const summary = ref','// 表格用完整账号记录'),
    block(source,'const quotaDaily','const probeOnBarPct')
  ].join('\n'),
  'accounts,accountsLoaded,accountsError,summaryLoaded,loadAccounts,loadSummary,quotaTotal,zeroQuota',{
    usageMap:ref({}),
    getCFAccounts:()=>{
      const request = deferred()
      accountRequests.push(request)
      return request.promise
    },
    getCFSummary:()=>{
      const request = deferred()
      summaryRequests.push(request)
      return request.promise
    },
    notify:(...args)=>notices.push(args),
    errMsg:e=>e instanceof Error ? e.message : String(e)
  })

  const firstAccounts = panel.loadAccounts()
  const firstSummary = panel.loadSummary()
  summaryRequests[0].resolve({data:{quota_daily:100000,probes_today:0}})
  await firstSummary
  assert.deepEqual([panel.accountsLoaded.value,panel.summaryLoaded.value,panel.zeroQuota.value],[false,true,false])
  accountRequests[0].resolve({data:{data:[{id:'a',enabled:true}]}})
  await firstAccounts
  assert.deepEqual([panel.quotaTotal.value,panel.zeroQuota.value],[100000,false])

  const previousAccounts = panel.accounts.value
  const failedAccounts = panel.loadAccounts()
  accountRequests[1].reject(new Error('accounts offline'))
  await failedAccounts
  assert.equal(panel.accounts.value,previousAccounts)
  assert.deepEqual([panel.accountsLoaded.value,panel.zeroQuota.value],[false,false])
  assert.equal(panel.accountsError.value,'accounts offline')
  assert.deepEqual(notices,[['加载账号失败：accounts offline','error']])

  const emptyAccounts = panel.loadAccounts()
  const nextSummary = panel.loadSummary()
  accountRequests[2].resolve({data:{data:[]}})
  await emptyAccounts
  assert.equal(panel.zeroQuota.value,false)
  summaryRequests[1].resolve({data:{quota_daily:100000,probes_today:0}})
  await nextSummary
  assert.deepEqual([panel.accountsLoaded.value,panel.summaryLoaded.value,panel.quotaTotal.value,panel.zeroQuota.value],[true,true,0,true])
  assert.equal(panel.accountsError.value,'')

  const explicitAccounts = panel.loadAccounts()
  const explicitSummary = panel.loadSummary()
  summaryRequests[2].resolve({data:{quota_daily:100000,quota_total:0,probes_today:0}})
  await explicitSummary
  assert.equal(panel.zeroQuota.value,false)
  accountRequests[3].resolve({data:{data:[{id:'a',enabled:true}]}})
  await explicitAccounts
  assert.deepEqual([panel.quotaTotal.value,panel.zeroQuota.value],[0,true])
})

test('F3 Sources edit refreshes list after close during save',async()=>{
  const s=src('pages/Sources.vue')
  const code=block(s,'const editDialogVisible','// ── fetch')+block(s,'function closeEdit','const headers')
  const defer=()=>{let resolve,reject;const promise=new Promise((res,rej)=>{resolve=res;reject=rej});return{promise,resolve,reject}}
  const row=id=>({id,type:'subscribe',identifier:id,info:'',priority:0})
  for(const reopen of [false,true]){
    const details=new Map([['s1',defer()],['s2',defer()]])
    const update=defer()
    const notices=[]
    let fetches=0
    const page=setup(code,'editForm,openEdit,submitEdit,closeEdit,editDialogVisible,editingId',{
      ref,reactive,computed,
      getSource:id=>details.get(id).promise,
      updateSource:()=>update.promise,
      notify:(...args)=>notices.push(args),
      fetchSources:async()=>{fetches++},
      errMsg:e=>e.message
    })
    const opening=page.openEdit(row('s1'))
    details.get('s1').resolve({data:{content:'B'}})
    await opening
    page.editForm.info='changed'
    const saving=page.submitEdit()
    page.closeEdit()
    if(reopen){
      const reopening=page.openEdit(row('s2'))
      details.get('s2').resolve({data:{content:'C'}})
      await reopening
    }
    update.resolve({data:{}})
    await saving
    assert.equal(fetches,1)
    assert.ok(notices.flat().includes('已保存'))
    assert.equal(page.editDialogVisible.value,reopen)
    if(reopen)assert.equal(page.editingId.value,'s2')
  }
})

test('F3 Sources create refreshes list after close during save',async()=>{
  const s=src('pages/Sources.vue')
  const code=block(s,'const createDialogVisible','// ── edit dialog')+block(s,'function openCreate','// ── edit ─')
  const defer=()=>{let resolve,reject;const promise=new Promise((res,rej)=>{resolve=res;reject=rej});return{promise,resolve,reject}}
  for(const reopen of [false,true]){
    const create=defer()
    const notices=[]
    let fetches=0
    const page=setup(code,'createForm,nodeForm,openCreate,closeCreate,submitCreate,createDialogVisible',{
      ref,reactive,computed,
      createSource:()=>create.promise,
      notify:(...args)=>notices.push(args),
      fetchSources:async()=>{fetches++},
      errMsg:e=>e.message
    })
    page.openCreate()
    page.createForm.content='https://example.com/sub'
    const saving=page.submitCreate()
    page.closeCreate()
    if(reopen)page.openCreate()
    create.resolve({status:201,data:{}})
    await saving
    assert.equal(fetches,1)
    assert.ok(notices.flat().includes('来源已创建'))
    assert.equal(page.createDialogVisible.value,reopen)
  }
  const dupCreate=defer()
  const dupNotices=[]
  let dupFetches=0
  const dupPage=setup(code,'createForm,nodeForm,openCreate,closeCreate,submitCreate,createDialogVisible,selectedSourceId,drawerVisible',{
    ref,reactive,computed,
    selectedSourceId:ref(null),
    drawerVisible:ref(false),
    createSource:()=>dupCreate.promise,
    notify:(...args)=>dupNotices.push(args),
    fetchSources:async()=>{dupFetches++},
    errMsg:e=>e.message
  })
  dupPage.openCreate()
  dupPage.createForm.content='https://example.com/sub'
  const dupSaving=dupPage.submitCreate()
  dupCreate.resolve({status:200,data:{id:'s1',identifier:'s1'}})
  await dupSaving
  assert.equal(dupFetches,1)
  assert.ok(dupNotices.flat().some(n=>typeof n==='string'&&n.includes('已存在')))
  assert.deepEqual([dupPage.selectedSourceId.value,dupPage.drawerVisible.value],['s1',true])
})

test('F3 Sponsors submit refreshes list after close during save',async()=>{
  const s=src('pages/Sponsors.vue')
  const code=block(s,'const tableData','async function handlePreview')
  const defer=()=>{let resolve,reject;const promise=new Promise((res,rej)=>{resolve=res;reject=rej});return{promise,resolve,reject}}
  for(const reopen of [false,true]){
    const create=defer()
    const notices=[]
    let requests=0
    const page=setup(code,'form,openCreate,closeForm,submitForm,dialogVisible,fetchSponsors',{
      ref,reactive,computed,
      useListRequest:()=>({loading:ref(false),bindPage:()=>{},begin:()=>1,isCurrent:()=>true,commit:()=>{},fail:()=>{},finish:()=>{}}),
      getSponsors:async()=>{requests++;return{data:{data:[],pagination:{total:0}}}},
      createSponsor:()=>create.promise,
      updateSponsor:async()=>{},
      deleteSponsor:async()=>{},
      notify:(...args)=>notices.push(args),
      errMsg:e=>e.message
    })
    page.openCreate()
    page.form.name='Sponsor'
    const saving=page.submitForm()
    page.closeForm()
    if(reopen)page.openCreate()
    create.resolve({data:{}})
    await saving
    assert.equal(requests,1)
    assert.ok(notices.flat().includes('已创建'))
    assert.equal(page.dialogVisible.value,reopen)
  }
})

test('F3 SourceDetailDrawer emits updated on save success only',async()=>{
  const s=src('components/SourceDetailDrawer.vue')
  const code=block(s,'const detail = ref','const priorityItems')+block(s,'const priorityQueues','async function loadFetchLogs')+block(s,'async function submitEdit','function close()')
  const defer=()=>{let resolve,reject;const promise=new Promise((res,rej)=>{resolve=res;reject=rej});return{promise,resolve,reject}}
  const source={id:'s1',type:'subscribe',identifier:'s1',info:'',content:'x',priority:0,ignore_dead:false}
  const events=[]
  let pending
  const drawer=setup(code,'detail,detailSessionSourceId,editForm,submitEdit,changePriority,handleIgnoreDead,editDialogVisible',{
    ref,reactive,computed,
    props:{sourceId:'s1',modelValue:true},
    emit:(...args)=>events.push(args),
    getSource:async()=>({data:{...source}}),
    updateSource:()=>{pending=defer();return pending.promise},
    ignoreDeadSource:()=>{pending=defer();return pending.promise},
    notify:()=>{},
    errMsg:e=>e.message
  })
  drawer.detail.value={...source}
  drawer.detailSessionSourceId.value='s1'
  drawer.editForm.value={...source,info:'changed',content:'B'}
  drawer.editDialogVisible.value=true
  const flush=async()=>{await Promise.resolve();await Promise.resolve();await Promise.resolve()}
  const saving=drawer.submitEdit()
  await flush()
  drawer.editDialogVisible.value=false
  pending.resolve({data:{}})
  await saving
  assert.deepEqual(events,[['updated','s1']])
  const prioritySaving=drawer.changePriority(7)
  assert.equal(drawer.detail.value.priority,7)
  await flush()
  pending.resolve({data:{}})
  await flush()
  await prioritySaving
  assert.deepEqual(events,[['updated','s1'],['updated','s1']])
  const ignoring=drawer.handleIgnoreDead(true)
  await flush()
  pending.resolve({data:{}})
  await flush()
  await ignoring
  assert.equal(drawer.detail.value.ignore_dead,true)
  assert.deepEqual(events,[['updated','s1'],['updated','s1'],['updated','s1']])
  const failing=drawer.changePriority(9)
  await flush()
  pending.reject(new Error('save failed'))
  await flush()
  await failing
  assert.equal(drawer.detail.value.priority,7)
  assert.equal(events.filter(([name])=>name==='updated').length,3)
})

test('F3 SourceDetailDrawer discards detail response started before a write and reloads after it settles',async()=>{
  const s=src('components/SourceDetailDrawer.vue')
  const code=block(s,'const detail = ref','const priorityItems')+block(s,'const priorityQueues','async function loadFetchLogs')+block(s,'async function submitEdit','function close()')
  const defer=()=>{let resolve,reject;const promise=new Promise((res,rej)=>{resolve=res;reject=rej});return{promise,resolve,reject}}
  const initial=defer()
  const saved=defer()
  const source={id:'s1',type:'subscribe',identifier:'s1',info:'',content:'x',priority:0,ignore_dead:false}
  let reads=0
  const drawer=setup(code,'detail,detailSessionSourceId,editForm,submitEdit,handleIgnoreDead,editDialogVisible,loadDetail',{
    ref,reactive,computed,
    props:{sourceId:'s1',modelValue:true},
    emit:()=>{},
    getSource:()=>++reads===1?initial.promise:Promise.resolve({data:{...source,ignore_dead:true}}),
    updateSource:()=>saved.promise,
    ignoreDeadSource:async()=>{},
    notify:()=>{},
    errMsg:e=>e.message
  })
  drawer.detail.value={...source}
  drawer.detailSessionSourceId.value='s1'
  drawer.editForm.value={...source,info:'changed'}
  const loading=drawer.loadDetail()
  const saving=drawer.submitEdit()
  await Promise.resolve()
  initial.resolve({data:{...source,info:'old'}})
  await Promise.resolve()
  await Promise.resolve()
  assert.notEqual(drawer.detail.value.info,'old')
  saved.resolve({data:{}})
  await saving
  await loading
  await Promise.resolve()
  await Promise.resolve()
  // stale GET discarded; submitEdit's own reload plus the deferred reload
  assert.equal(reads,3)
  assert.equal(drawer.detail.value.ignore_dead,true)
})

test('F3 SourceDetailDrawer waits for and serializes ignore-dead writes',async()=>{
  const s=src('components/SourceDetailDrawer.vue')
  const code=block(s,'const detail = ref','const priorityItems')+block(s,'const priorityQueues','async function loadFetchLogs')+block(s,'async function submitEdit','function close()')
  const defer=()=>{let resolve,reject;const promise=new Promise((res,rej)=>{resolve=res;reject=rej});return{promise,resolve,reject}}
  const source={id:'s1',type:'subscribe',identifier:'s1',info:'',content:'x',priority:0,ignore_dead:false}
  const events=[], writes=[]
  const drawer=setup(code,'detail,detailSessionSourceId,handleIgnoreDead,editReady,editDialogVisible',{
    ref,reactive,computed,
    props:{sourceId:'s1',modelValue:true},
    emit:(...args)=>events.push(args),
    ignoreDeadSource:(id,val)=>{const d=defer();writes.push({id,val,...d});return d.promise},
    notify:()=>{},
    errMsg:e=>e.message,
  })
  drawer.detail.value={...source}
  drawer.detailSessionSourceId.value='s1'
  const first=drawer.handleIgnoreDead(true)
  const second=drawer.handleIgnoreDead(false)
  assert.deepEqual(writes.map(({id,val})=>[id,val]),[['s1',true]])
  writes[0].resolve({data:{}})
  for(let i=0;i<8;i++) await Promise.resolve()
  assert.deepEqual(writes.map(({id,val})=>[id,val]),[['s1',true],['s1',false]])
  writes[1].reject(new Error('save failed'))
  await Promise.all([first,second])
  // R9-10: the first toggle succeeded server-side, so the display must
  // settle on that last successful value, not the pre-queue value.
  assert.equal(drawer.detail.value.ignore_dead,true)
  // R12: the first toggle landed server-side, so the parent must hear
  // about it even though the queued second toggle failed.
  assert.deepEqual(events,[['updated','s1']])
})

test('F3 SourceDetailDrawer serializes rapid priority writes and rolls back latest failure',async()=>{
  const s=src('components/SourceDetailDrawer.vue')
  const code=block(s,'const detail = ref','const priorityItems')+block(s,'const priorityQueues','async function loadFetchLogs')+block(s,'async function submitEdit','function close()')
  const defer=()=>{let resolve,reject;const promise=new Promise((res,rej)=>{resolve=res;reject=rej});return{promise,resolve,reject}}
  const source={id:'s1',type:'subscribe',identifier:'s1',info:'',content:'x',priority:0,ignore_dead:false}
  const events=[], writes=[]
  const drawer=setup(code,'detail,detailSessionSourceId,changePriority,editReady',{
    ref,reactive,computed,
    props:{sourceId:'s1',modelValue:true},
    emit:(...args)=>events.push(args),
    updateSource:(id,payload)=>{const d=defer();writes.push({id,payload,...d});return d.promise},
    notify:()=>{},
    errMsg:e=>e.message,
  })
  drawer.detail.value={...source}
  drawer.detailSessionSourceId.value='s1'
  const first=drawer.changePriority(1)
  const second=drawer.changePriority(2)
  assert.deepEqual(writes.map(({id,payload})=>[id,payload]),[['s1',{ priority:1}]])
  writes[0].resolve({data:{}})
  for(let i=0;i<8;i++) await Promise.resolve()
  assert.deepEqual(writes.map(({id,payload})=>[id,payload]),[['s1',{ priority:1}],['s1',{ priority:2}]])
  writes[1].reject(new Error('save failed'))
  await Promise.all([first,second])
  assert.equal(drawer.detail.value.priority,1)
  assert.equal(events.filter(([name])=>name==='updated').length,1)
})

test('F3 ExtAccessCard resyncs failed token mutations and keeps dirty drafts on reload failure',async()=>{
  const s=src('components/ExtAccessCard.vue')
  const code=block(s,'const emit = defineEmits','onMounted(load)')
  const notifications=[],updates=[]
  const CustomEvent=class {constructor(type,init){this.type=type;this.detail=init?.detail}}
  const window={location:{hostname:'example.com'},dispatchEvent:event=>notifications.push(event.detail)}
  let access={token:String.fromCharCode(111,108,100,45,116,111,107,101,110,45,49,50,51,52,53,54),enabled:true,public_host:'example.com',urls:{clash:'',singbox:'',base64:''},lan_port:21380}
  let reads=0
  const card=setup(code,'load,saveToken,doRotate,tokenDraft,saving,info,loadError',{
    ref,computed,
    defineEmits:()=> (event,info)=>updates.push([event,info]),
    useOneShot:()=>()=>{},
    window,CustomEvent,
    getExtAccess:async()=>({data:{...access}}),
    setExtToken:async token=>{access={...access,token};throw new Error('write timeout')},
    rotateExtToken:async()=>{access={...access,token:String.fromCharCode(114,111,116,97,116,101,100,45,116,111,107,101,110,45,49,50,51,52,53,54)};throw new Error('rotate timeout')},
    errMsg:e=>e.message,
  })
  await card.load()
  card.tokenDraft.value='new-token-123456'
  await card.saveToken()
  assert.equal(card.info.value.token,'new-token-123456')
  assert.equal(card.tokenDraft.value,'new-token-123456')
  assert.equal(card.saving.value,false)
  card.tokenDraft.value='stale-draft-123456'
  await card.doRotate()
  assert.equal(card.info.value.token,'rotated-token-123456')
  assert.equal(card.tokenDraft.value,'rotated-token-123456')
  assert.equal(card.saving.value,false)
  const failing=setup(code,'load,saveToken,tokenDraft,saving,info,loadError',{
    ref,computed,
    defineEmits:()=>()=>{},
    useOneShot:()=>()=>{},
    window,CustomEvent,
    getExtAccess:async()=>{reads++;if(reads===1)return{data:{...access}};throw new Error('read timeout')},
    setExtToken:async()=>{throw new Error('write timeout')},
    errMsg:e=>e.message,
  })
  await failing.load()
  failing.tokenDraft.value='stale-draft-123456'
  await failing.saveToken()
  assert.equal(failing.info.value,null)
  assert.equal(failing.tokenDraft.value,'stale-draft-123456')
  assert.equal(failing.saving.value,false)
  assert.equal(failing.loadError.value,'read timeout')
  assert.ok(notifications.some(item=>item?.text?.includes('保存令牌失败')))
  assert.ok(updates.some(([event,info])=>event==='updated'&&info===null))
})

test('R16 E-3 ExtAccessCard keeps dirty drafts on reload failure and disables inputs while loading',async()=>{
  const s=src('components/ExtAccessCard.vue')
  const code=block(s,'const emit = defineEmits','onMounted(load)')
  let reads=0
  const card=setup(code,'load,tokenDraft,hostDraft,loadError,loading',{
    ref,computed,
    defineEmits:()=>()=>{},
    useOneShot:()=>()=>{},
    window:{location:{hostname:'example.com'},dispatchEvent:()=>{}},
    CustomEvent:class {},
    getExtAccess:async()=>{if(++reads===1)return{data:{token:String.fromCharCode(111,108,100,45,116,111,107,101,110,45,49,50,51,52,53,54),enabled:true,public_host:'example.com',urls:{clash:'',singbox:'',base64:''},lan_port:21380}};throw new Error('read timeout')},
    setExtToken:async()=>{},
    errMsg:e=>e.message,
  })
  await card.load()
  card.tokenDraft.value='dirty-token-123456'
  card.hostDraft.value='dirty.example.com'
  await card.load()
  assert.equal(card.tokenDraft.value,'dirty-token-123456')
  assert.equal(card.hostDraft.value,'dirty.example.com')
  assert.equal(card.loadError.value,'read timeout')
  assert.equal(card.loading.value,false)
  assert.match(s,/<v-text-field[^>]*v-model="tokenDraft"[^>]*:disabled="loading \|\| saving"/)
  assert.match(s,/<v-text-field[^>]*v-model="hostDraft"[^>]*:disabled="loading \|\| saving"/)
})

test('R10 drawer edit cannot reopen on stale detail during/after save reload',async()=>{
  const s=src('components/SourceDetailDrawer.vue')
  const code=block(s,'const detail = ref','const priorityItems')+block(s,'const priorityQueues','async function loadFetchLogs')+block(s,'function openEdit','function close()')
  const defer=()=>{let resolve,reject;const promise=new Promise((res,rej)=>{resolve=res;reject=rej});return{promise,resolve,reject}}
  const source={id:'s1',type:'subscribe',identifier:'s1',info:'old',content:'x',priority:0,ignore_dead:false}
  const notices=[]
  let reload=defer()
  const drawer=setup(code,'detail,detailSessionSourceId,editForm,openEdit,submitEdit,editDialogVisible,editLoading',{
    ref,reactive,computed,
    props:{sourceId:'s1',modelValue:true},
    emit:()=>{},
    getSource:()=>reload.promise,
    updateSource:async()=>({data:{}}),
    ignoreDeadSource:async()=>{},
    notify:(...args)=>notices.push(args),
    errMsg:e=>e.message
  })
  drawer.detail.value={...source}
  drawer.detailSessionSourceId.value='s1'
  drawer.openEdit()
  drawer.editForm.value.info='new'
  const saving=drawer.submitEdit()
  for(let i=0;i<8;i++) await Promise.resolve()
  // Save landed, reload still pending: editor must not reopen seeded old.
  assert.equal(drawer.editDialogVisible.value,false)
  drawer.openEdit()
  assert.equal(drawer.editDialogVisible.value,false)
  // Reload fails: not a save failure, and detail already carries saved value.
  reload.reject(new Error('read timeout'))
  await saving
  assert.ok(notices.some(([text])=>text==='已保存'))
  assert.ok(!notices.some(([text])=>String(text).includes('保存失败')))
  assert.ok(notices.some(([text,color])=>String(text).includes('刷新详情失败')&&color==='warning'))
  assert.equal(drawer.detail.value.info,'new')
  drawer.openEdit()
  assert.equal(drawer.editDialogVisible.value,true)
  assert.equal(drawer.editForm.value.info,'new')
})

test('R10 drawer priority save refreshes detail replaced by close/reopen',async()=>{
  const s=src('components/SourceDetailDrawer.vue')
  const code=block(s,'const detail = ref','const priorityItems')+block(s,'const priorityQueues','async function loadFetchLogs')+block(s,'function openEdit','function close()')
  const defer=()=>{let resolve,reject;const promise=new Promise((res,rej)=>{resolve=res;reject=rej});return{promise,resolve,reject}}
  const source={id:'s1',type:'subscribe',identifier:'s1',info:'',content:'x',priority:0,ignore_dead:false}
  const put=defer()
  let reads=0
  const drawer=setup(code,'detail,detailSessionSourceId,changePriority',{
    ref,reactive,computed,
    props:{sourceId:'s1',modelValue:true},
    emit:()=>{},
    getSource:async()=>{reads++;return{data:{...source,priority:2}}},
    updateSource:()=>put.promise,
    ignoreDeadSource:async()=>{},
    notify:()=>{},
    errMsg:e=>e.message
  })
  drawer.detail.value={...source}
  drawer.detailSessionSourceId.value='s1'
  const saving=drawer.changePriority(2)
  // Close/reopen while PUT in flight: fresh detail object with old priority.
  drawer.detail.value={...source,priority:0}
  put.resolve({data:{}})
  await saving
  for(let i=0;i<8;i++) await Promise.resolve()
  assert.ok(reads>=1)
  assert.equal(drawer.detail.value.priority,2)
})

test('R10 listRequest invalidate restores displayed page',async()=>{
  const s=src('utils/listRequest.ts').replace(/^import.*$/m,'').replace('export function','function')
  const {useListRequest}=setup(s,'useListRequest',{ref})
  const page=ref(1)
  const list=useListRequest()
  list.bindPage(page)
  const first=list.begin(1)
  list.commit(first); list.finish(first)
  page.value=2
  const turn=list.begin(2)
  list.invalidate()
  assert.equal(page.value,1)
  assert.equal(list.isCurrent(turn),false)
  assert.equal(list.loading.value,false)
})

test('R10 clipboard fallback removes textarea when copy throws',async()=>{
  const s=src('utils/clipboard.ts').replace('export async function','async function')
  for(const failAt of ['focus','execCommand']){
    const removed=[]
    const ta={value:'',style:{},setAttribute(){},focus(){if(failAt==='focus')throw new Error('no focus')},select(){},setSelectionRange(){},remove(){removed.push(this)}}
    const {copyText}=setup(s,'copyText',{
      navigator:{},
      window:{isSecureContext:false},
      document:{createElement:()=>ta,body:{appendChild(){}},execCommand(){if(failAt==='execCommand')throw new Error('denied');return true}}
    })
    assert.equal(await copyText('hello'),false)
    assert.deepEqual(removed,[ta])
  }
})

test('R10 submit forms disable inputs while saving',async()=>{
  const sources=src('pages/Sources.vue')
  for(const field of ['createForm.type','createForm.content','nodeForm.formatType','nodeForm.nodeContent','createForm.identifier','createForm.info'])
    assert.match(sources,new RegExp('v-model="'+field.replace('.','\\.')+'"[\\s\\S]{0,400}?:disabled="createLoading"'),field)
  assert.equal((sources.match(/:disabled="editDetailLoading \|\| editLoading"/g)||[]).length,5) // 4 fields + save button
  const sponsors=src('pages/Sponsors.vue')
  assert.equal((sponsors.match(/:disabled="formLoading"/g)||[]).length,4) // 3 fields + ExprEditor
  const expr=src('components/ExprEditor.vue')
  assert.match(expr,/disabled\?: boolean/)
  assert.match(expr,/:disabled="props\.disabled"/)
})

// ── R12 group E ────────────────────────────────────────────────────────

const stubListRequest = () => ({
  loading: ref(false), bindPage() {}, begin: () => 1, isCurrent: () => true,
  commit() {}, fail() {}, finish() {}, invalidate() {},
})
const seqStub = responses => {
  let i = 0
  const calls = []
  const fn = async params => { calls.push(params); return responses[i++] }
  fn.calls = calls
  return fn
}
const pageRes = (rows, total) => ({ data: { data: rows, pagination: { total } } })

test('R12 nginx /api/ body limit matches core 8MiB', () => {
  const conf = readFileSync(new URL('../nginx.conf', import.meta.url), 'utf8').replaceAll('\r\n', '\n')
  // Strip # comments first: a commented-out directive (or location)
  // must not satisfy the assertion.
  const active = conf.split('\n').map(l => l.replace(/#.*$/, '')).join('\n')
  assert.match(active, /location \/api\/ \{[^}]*^\s*client_max_body_size 8m;/m)
})

test('R12 server-paged lists step back from an emptied last page, including total=0', async () => {
  const lists = [
    ['pages/Nodes.vue', 'fetchNodes', api => ({ getNodes: api, searchNodes: api })],
    ['pages/Sources.vue', 'fetchSources', api => ({ getSources: api, searchSources: api })],
    ['pages/Sponsors.vue', 'fetchSponsors', api => ({ getSponsors: api })],
  ]
  for (const [file, fetchName, wrap] of lists) {
    const s = src(file)
    const code = block(s, 'const tableData', file.includes('Sponsors') ? 'async function handleDelete' : 'function handleFilter')
    for (const total of [5, 0]) {
      const api = seqStub([pageRes([], total), pageRes(total ? [{ id: 'r1' }] : [], total)])
      const page = setup(code, `tableData,total,page,${fetchName}`, {
        useListRequest: stubListRequest, notify() {}, errMsg: e => String(e), ...wrap(api),
      })
      page.page.value = 3
      await page[fetchName]()
      assert.equal(page.page.value, 1, `${file} total=${total}`)
      assert.equal(page.total.value, total, `${file} total=${total}`)
      assert.equal(api.calls.length, 2, `${file} total=${total}`)
      assert.equal(api.calls[1].page, 1, `${file} total=${total}`)
    }
  }
  // Logs pages its two tabs independently.
  const logs = src('pages/Logs.vue')
  const code = block(logs, 'const fetchLogs', 'function onTabChange')
  for (const total of [5, 0]) {
    const fetchApi = seqStub([pageRes([], total), pageRes(total ? [{ id: 1 }] : [], total)])
    const checkApi = seqStub([pageRes([], total), pageRes(total ? [{ id: 2 }] : [], total)])
    const page = setup(code, 'loadFetchLogs,fetchPage,fetchTotal,loadCheckLogs,checkPage,checkTotal', {
      getFetchLogs: fetchApi, getCheckLogs: checkApi,
    })
    await page.loadFetchLogs(3)
    assert.deepEqual([page.fetchPage.value, page.fetchTotal.value], [1, total])
    await page.loadCheckLogs(3)
    assert.deepEqual([page.checkPage.value, page.checkTotal.value], [1, total])
  }
})

test('R12 server-paged tables disable client-side sorting on every column', () => {
  // Evaluate each *headers array literal instead of matching single
  // lines, so a column written across multiple lines (or nested under
  // children) cannot escape the assertion.
  const arrayLiteral = (s, open) => {
    let depth = 0, quote = null
    for (let i = open; i < s.length; i++) {
      const ch = s[i], next = s[i + 1]
      if (quote) {
        if (ch === '\\') i++
        else if (ch === quote) quote = null
      } else if (ch === "'" || ch === '"' || ch === '`') quote = ch
      else if (ch === '/' && next === '/') { while (i < s.length && s[i] !== '\n') i++ }
      else if (ch === '/' && next === '*') { i = s.indexOf('*/', i + 2); assert.ok(i >= 0); i++ }
      else if (ch === '[') depth++
      else if (ch === ']' && --depth === 0) return s.slice(open, i + 1)
    }
    assert.fail('unterminated headers array')
  }
  for (const file of ['pages/Sources.vue', 'pages/Sponsors.vue', 'pages/Logs.vue',
    'components/NodeDetailDrawer.vue', 'components/SourceDetailDrawer.vue']) {
    const s = src(file)
    const decls = [...s.matchAll(/const\s+\w*[Hh]eaders\s*=\s*\[/g)]
    assert.ok(decls.length > 0, file)
    let columns = 0
    const walk = cols => {
      for (const col of cols) {
        columns++
        assert.equal(col.sortable, false, `${file}: column ${col.key}`)
        if (col.children) walk(col.children)
      }
    }
    for (const decl of decls) {
      const literal = arrayLiteral(s, decl.index + decl[0].length - 1)
      walk(setup(`const __headers = ${literal}`, '__headers').__headers)
    }
    assert.ok(columns > 0, file)
  }
})

test('R12 ExtAccessCard reload preserves the other field draft and a failed draft', async () => {
  const s = src('components/ExtAccessCard.vue')
  const code = block(s, 'const emit = defineEmits', 'onMounted(load)')
  let access = { token: String.fromCharCode(111,108,100,45,116,111,107,101,110,45,49,50,51,52,53,54), enabled: true, public_host: 'old.example.com', urls: {}, lan_port: 21380 }
  const CustomEvent = class { constructor(type, init) { this.type = type; this.detail = init?.detail } }
  const card = setup(code, 'load,saveToken,saveHost,tokenDraft,hostDraft,info', {
    defineEmits: () => () => {},
    useOneShot: () => () => {},
    window: { location: { hostname: 'example.com' }, dispatchEvent() {} },
    CustomEvent,
    getExtAccess: async () => ({ data: { ...access } }),
    setExtToken: async () => { throw new Error('write failed') },
    setExtHost: async host => { access = { ...access, public_host: host } },
    errMsg: e => e.message,
  })
  await card.load()
  card.tokenDraft.value = 'unsaved-token-123456'
  card.hostDraft.value = 'new.example.com'
  await card.saveHost()
  assert.equal(card.tokenDraft.value, 'unsaved-token-123456')
  assert.equal(card.hostDraft.value, 'new.example.com')
  card.hostDraft.value = 'other.example.com'
  await card.saveToken()
  assert.equal(card.tokenDraft.value, 'unsaved-token-123456')
  assert.equal(card.hostDraft.value, 'other.example.com')
  assert.equal(card.info.value.token, 'old-token-123456')
})

test('subscription links honor UI proxy, direct mapping, and explicit API precedence', () => {
  const code = src('utils/apiBase.ts').replaceAll('import.meta.env', 'env').replace(/^export /gm, '')
  const address = (origin, base = '') => setup(code, 'linkBase', {
    env: { VITE_API_BASE: base }, window: { location: new URL(origin) },
  }).linkBase
  const ui = address('https://panel.example:8443/format')
  assert.equal(ui(31380, true), 'https://panel.example:8443')
  assert.equal(ui(31380, false), 'http://panel.example:31380')
  assert.equal(address('http://panel.example:21381')(21380), 'http://panel.example:21381')
  assert.equal(address('http://[::1]:21381')(31380, false), 'http://[::1]:31380')
  const external = address('https://panel.example', 'https://api.example/v2/')
  for (const proxy of [true, false]) assert.equal(external(31380, proxy), 'https://api.example/v2')
})

for (const kind of ['node', 'source']) {
  test(kind + ' preview invalidates on edit, ignores late replies and preserves only current matches', async () => {
    const requests = [], alerts = []
    const form = setup(block(src('pages/Filter.vue'), 'const activeTab', 'const nodeHeaders'),
      'nodeExpr,sourceExpr,nodeResults,sourceResults,nodeLoading,sourceLoading,previewNodes,previewSources', {
        previewFilter: () => new Promise((resolve, reject) => requests.push({ resolve, reject })),
        notify: msg => alerts.push(msg), errMsg: String,
      })
    const expr = form[kind + 'Expr'], rows = form[kind + 'Results'], loading = form[kind + 'Loading']
    const preview = kind === 'node' ? form.previewNodes : form.previewSources
    const reply = id => ({ data: { [kind + 's']: [{ id }] } })
    expr.value = 'true'
    const first = preview()
    assert.equal(loading.value, true)
    expr.value = 'false'
    assert.equal(loading.value, false)
    expr.value = 'true'
    const second = preview()
    requests[0].resolve(reply('old'))
    await first
    assert.equal(rows.value.length, 0)
    assert.equal(alerts.length, 0)
    assert.equal(loading.value, true)
    requests[1].resolve(reply('new'))
    await second
    assert.equal(rows.value[0].id, 'new')
    const retry = preview()
    requests[2].reject(new Error('offline'))
    await retry
    assert.equal(rows.value[0].id, 'new')
    expr.value = ''
    assert.equal(rows.value.length, 0)
    assert.equal(loading.value, false)
  })
}

test('R12 LAN subscription links are plain http and observability errors hide empty states', () => {
  for (const file of ['pages/Dashboard.vue', 'pages/FormatConfigs.vue', 'pages/CFPanel.vue'])
    assert.doesNotMatch(src(file), /window\.location\.protocol/, file)
  // R13/E-17: link base derivation is shared via utils/apiBase (VITE_API_BASE
  // first, else plain-http LAN listener); pages must use it, not re-derive.
  for (const file of ['pages/Dashboard.vue', 'pages/FormatConfigs.vue', 'pages/CFPanel.vue', 'components/ExtAccessCard.vue'])
    assert.match(src(file), /linkBase\(/, file)
  assert.match(src('utils/apiBase.ts'), /`http:\/\/\$\{window\.location\.hostname/)
  assert.match(src('utils/apiBase.ts'), /VITE_API_BASE/)
  const obs = src('components/DashboardObservability.vue')
  assert.equal((obs.match(/v-else-if="!obsError" class="obs-empty"/g) || []).length, 2)
})

test('R12 Dashboard copy failure notifies', async () => {
  const notices = []
  const { copyUrl } = setup(block(src('pages/Dashboard.vue'), 'async function copyUrl', '// Each of these'),
    'copyUrl', {
      copyText: async () => false, copiedKey: ref(null), oneShot: () => {},
      notify: (...args) => notices.push(args),
    })
  await copyUrl('clash', 'http://example.com/clash')
  assert.deepEqual(notices, [['复制失败，请手动复制', 'error']])
})

test('R12 SourceDetailDrawer tab loads are sequence-guarded and deduplicated', async () => {
  const s = src('components/SourceDetailDrawer.vue')
  const code = block(s, 'const detail = ref', 'const priorityItems') +
    block(s, 'const priorityQueues', 'function openEdit')
  const defer = () => { let resolve; const promise = new Promise(res => { resolve = res }); return { promise, resolve } }
  const logReqs = [], nodeReqs = []
  const drawer = setup(code, 'fetchLogs,loadingLogs,sourceNodes,nodesTotal,loadingNodes,loadFetchLogs,loadSourceNodes,onTabChange', {
    props: { sourceId: 's1', modelValue: true },
    emit: () => {}, watch: () => {},
    getSource: async () => ({ data: { id: 's1' } }),
    getFetchLogs: () => { const d = defer(); logReqs.push(d); return d.promise },
    getSourceNodes: () => { const d = defer(); nodeReqs.push(d); return d.promise },
    notify: () => {}, errMsg: e => e.message,
  })
  const first = drawer.loadFetchLogs()
  drawer.onTabChange('logs') // already loading: no duplicate request
  assert.equal(logReqs.length, 1)
  const second = drawer.loadFetchLogs()
  logReqs[0].resolve({ data: { data: [{ id: 'old' }] } })
  await first
  assert.equal(drawer.loadingLogs.value, true) // stale finally must not clear it
  assert.deepEqual(drawer.fetchLogs.value, [])
  logReqs[1].resolve({ data: { data: [{ id: 'new' }] } })
  await second
  assert.deepEqual([drawer.fetchLogs.value[0].id, drawer.loadingLogs.value], ['new', false])

  const firstNodes = drawer.loadSourceNodes()
  const secondNodes = drawer.loadSourceNodes()
  nodeReqs[0].resolve({ data: { data: [{ id: 'old' }], pagination: { total: 1 } } })
  await firstNodes
  assert.equal(drawer.loadingNodes.value, true)
  nodeReqs[1].resolve({ data: { data: [{ id: 'new' }], pagination: { total: 7 } } })
  await secondNodes
  assert.deepEqual([drawer.sourceNodes.value[0].id, drawer.nodesTotal.value, drawer.loadingNodes.value], ['new', 7, false])
})

test('R12 SourceDetailDrawer edit cannot open on an optimistic priority', async () => {
  const s = src('components/SourceDetailDrawer.vue')
  const code = block(s, 'const detail = ref', 'const priorityItems') +
    block(s, 'const priorityQueues', 'async function loadFetchLogs') +
    block(s, 'function openEdit', 'function close()')
  const defer = () => { let resolve, reject; const promise = new Promise((res, rej) => { resolve = res; reject = rej }); return { promise, resolve, reject } }
  const source = { id: 's1', type: 'subscribe', identifier: 's1', info: '', content: 'x', priority: 0, ignore_dead: false }
  const put = defer()
  const notices = []
  const drawer = setup(code, 'detail,detailSessionSourceId,editForm,editDialogVisible,openEdit,changePriority,priorityPendingSources', {
    props: { sourceId: 's1', modelValue: true },
    emit: () => {},
    getSource: async () => ({ data: { ...source } }),
    updateSource: () => put.promise,
    ignoreDeadSource: async () => {},
    notify: (...args) => notices.push(args),
    errMsg: e => e.message,
  })
  drawer.detail.value = { ...source }
  drawer.detailSessionSourceId.value = 's1'
  const saving = drawer.changePriority(2)
  assert.equal(drawer.detail.value.priority, 2) // optimistic
  assert.ok(drawer.priorityPendingSources.value.has('s1'))
  drawer.openEdit()
  assert.equal(drawer.editDialogVisible.value, false)
  assert.ok(notices.some(([text, color]) => String(text).includes('优先级保存中') && color === 'warning'))
  put.resolve({ data: {} })
  await saving
  assert.equal(drawer.priorityPendingSources.value.has('s1'), false)
  drawer.openEdit()
  assert.equal(drawer.editDialogVisible.value, true)
  assert.equal(drawer.editForm.value.priority, 2)
})

test('R12 NodeDetailDrawer resets pagination when opening another node', async () => {
  const s = src('components/NodeDetailDrawer.vue')
  const code = block(s, 'const detail = ref', 'function onTabChange')
  let watchCb
  const drawer = setup(code,
    'initialTotal,deepTotal,initialPage,deepPage,displayedInitialPage,displayedDeepPage,loadingInitial,loadingDeep', {
      props: { nodeId: 'b', modelValue: true },
      emit: () => {},
      watch: (_source, cb) => { watchCb = cb },
      getNode: async () => ({ data: { id: 'b' } }),
      getInitialChecks: async () => ({ data: { data: [], pagination: { total: 0 } } }),
      getDeepChecks: async () => ({ data: { data: [], pagination: { total: 0 } } }),
      getCheckers: async () => ({ data: { checkers: [] } }),
      notify: () => {}, errMsg: e => e.message,
    })
  drawer.initialTotal.value = 99; drawer.deepTotal.value = 88
  drawer.initialPage.value = 3; drawer.deepPage.value = 4
  drawer.displayedInitialPage.value = 3; drawer.displayedDeepPage.value = 4
  drawer.loadingInitial.value = true; drawer.loadingDeep.value = true
  watchCb([true])
  assert.deepEqual(
    [drawer.initialTotal.value, drawer.deepTotal.value, drawer.initialPage.value, drawer.deepPage.value,
     drawer.displayedInitialPage.value, drawer.displayedDeepPage.value,
     drawer.loadingInitial.value, drawer.loadingDeep.value],
    [0, 0, 1, 1, 1, 1, false, false])
})

test('R12 CFPanel ECH unknown state and single-check summary refresh', async () => {
  const s = src('pages/CFPanel.vue')
  assert.match(s, /ECH \{\{ !summary \? "—" : summary\.ech_enabled \? "已开启" : "已关闭" \}\}/)
  assert.match(s, /:color="!summary \? 'grey'/)
  const code = block(s, 'const checking', '// ── summary') + block(s, 'const checkingAll', '// 加载失败时')
  const accounts = ref([
    { id: 'a', name: 'a', worker_url: 'https://a.example.com', health: 'down' },
    { id: 'b', name: 'b', worker_url: 'https://b.example.com', health: 'down' },
  ])
  let summaryCalls = 0
  let discarded = false
  const panel = setup(code, 'check,checkAll', {
    accounts,
    accountHealthVersions: new Map(),
    checkCFAccount: async () => discarded ? { data: { discarded: true } } : { data: { health: 'ok', checked_at: 't' } },
    loadSummary: async () => { summaryCalls++ },
    notify: () => {}, errMsg: e => e.message, healthText: h => h,
  })
  await panel.check(accounts.value[0])
  assert.equal(summaryCalls, 1)
  await panel.checkAll()
  assert.equal(summaryCalls, 2) // once for the whole loop, not per account
  discarded = true
  accounts.value[0].health = 'unknown'
  await panel.check(accounts.value[0])
  assert.equal(accounts.value[0].health, 'unknown')
  assert.equal(summaryCalls, 2)
})

test('R12 CFPanel token save surfaces server reason and refresh failure', async () => {
  const s = src('pages/CFPanel.vue')
  // loadAccounts reports its outcome instead of only swallowing it.
  const accountsCode = block(s, 'const accounts = ref', '// 账号的完整字段')
  const outcomes = seqStub([{ data: { data: [] } }])
  let failNext = false
  const loader = setup(accountsCode, 'loadAccounts,accountsError', {
    getCFAccounts: async () => { if (failNext) throw new Error('list down'); return outcomes() },
    notify: () => {}, errMsg: e => e.message,
  })
  assert.equal(await loader.loadAccounts(), true)
  failNext = true
  assert.equal(await loader.loadAccounts(), false)
  assert.equal(loader.accountsError.value, 'list down')

  const code = block(s, 'const tokenDialog', 'const remainingQuota')
  const notices = []
  let tokenBehavior = async () => { throw { response: { data: { error: 'bad token reason' } }, message: 'Request failed with status code 400' } }
  let refreshResult = true
  const panel = setup(code, 'openTokenDialog,tokenInput,saveToken', {
    setCFToken: (...args) => tokenBehavior(...args),
    loadAccounts: async () => refreshResult,
    loadUsages: async () => {},
    accountsError: ref('list down'),
    notify: (...args) => notices.push(args),
    errMsg: e => e?.response?.data?.error || String(e),
  })
  panel.openTokenDialog({ id: 'a', name: 'a' })
  panel.tokenInput.value = 'tok'
  await panel.saveToken()
  assert.ok(notices.some(([text]) => String(text).includes('bad token reason')))
  assert.ok(!notices.some(([text]) => String(text).includes('Request failed')))
  tokenBehavior = async () => ({ data: {} })
  refreshResult = false
  panel.openTokenDialog({ id: 'a', name: 'a' })
  panel.tokenInput.value = 'tok'
  await panel.saveToken()
  assert.ok(notices.some(([text, color]) => String(text).includes('列表刷新失败：list down') && color === 'warning'))
})

test('R13 AdminLayout single snackbar channel, closed by one-shot timers (E-6)', () => {
  const s = src('layouts/AdminLayout.vue')
  assert.doesNotMatch(s, /:timeout="(3000|2500)"/)
  // One snackbar only: interceptor errors and page notify share it, so a
  // failure cannot double-toast in two stacked snackbars.
  assert.equal((s.match(/<v-snackbar/g) || []).length, 1)
  assert.equal((s.match(/:timeout="-1"/g) || []).length, 1)
  assert.match(s, /function onApiError[\s\S]*?apiOk\.value =/)
  assert.match(s, /oneShot\(\(\) => \(apiOk\.value = null\), 3000\)/)
  assert.match(s, /oneShot\(\(\) => \(apiOk\.value = null\), 2500\)/)
})

test('R12 FormatConfigs save snapshots and warns about in-flight edits', async () => {
  const s = src('pages/FormatConfigs.vue')
  const code = block(s, 'async function saveTab', 'async function copyUrl')
  const tabs = reactive({
    clash: { config: { template: 'original' }, loading: false, saving: false, loaded: true, etag: '"etag-1"' },
    singbox: { config: { template: 'clean' }, loading: false, saving: false, loaded: true },
    base64: { config: {}, loading: false, saving: false, loaded: false },
  })
  const notices = []
  let sent, sentEtag
  const page = setup(code, 'saveTab', {
    tabs,
    formatLabels: { clash: 'Clash', singbox: 'Sing-box', base64: 'Base64' },
    updateFormatConfig: async (fmt, payload, etag) => {
      sent = payload
      sentEtag = etag
      if (fmt === 'clash') tabs.clash.config.template = 'edited during save'
      return { headers: { etag: '"etag-2"' } }
    },
    notify: (...args) => notices.push(args),
  })
  await page.saveTab('clash')
  assert.equal(sent.config.template, 'original')
  // The loaded generation's ETag travels as If-Match (cross-review L7),
  // and the response ETag replaces it for the next save.
  assert.equal(sentEtag, '"etag-1"')
  assert.equal(tabs.clash.etag, '"etag-2"')
  assert.equal(tabs.clash.config.template, 'edited during save')
  assert.ok(notices.some(([text, color]) => String(text).includes('新的未保存修改') && color === 'warning'))
  await page.saveTab('singbox')
  assert.ok(notices.some(([text, color]) => text === 'Sing-box 配置已保存' && color === undefined))
})

test('R16 E-4 refuses editing while a post-write detail refresh is pending', async () => {
  const s = src('components/SourceDetailDrawer.vue')
  const code = block(s, 'const detail = ref', 'const priorityItems') +
    block(s, 'const priorityQueues', 'async function loadFetchLogs') +
    block(s, 'function openEdit', 'function close()')
  assert.match(s, /if \(loadingDetail\.value\) \{\s*notify\('详情刷新中，请稍后再编辑', 'warning'\)/)
  assert.match(s, /:disabled="[^"]*loadingDetail[^"]*"/)
  const defer = () => { let resolve, reject; const promise = new Promise((res, rej) => { resolve = res; reject = rej }); return { promise, resolve, reject } }
  const source = { id: 's1', type: 'subscribe', identifier: 's1', info: '', content: 'x', priority: 0, ignore_dead: false }
  const get = defer()
  const put = defer()
  const notices = []
  const drawer = setup(code, 'detail,detailSessionSourceId,editForm,editDialogVisible,openEdit,changePriority,priorityPendingSources,loadingDetail', {
    props: { sourceId: 's1', modelValue: true },
    emit: () => {},
    getSource: () => get.promise,
    updateSource: () => put.promise,
    ignoreDeadSource: async () => {},
    notify: (...args) => notices.push(args),
    errMsg: e => e.message,
  })
  drawer.detail.value = { ...source, priority: 0 }
  drawer.detailSessionSourceId.value = 's1'
  const saving = drawer.changePriority(2)
  drawer.detail.value = { ...source, priority: 0 }
  put.resolve({ data: {} })
  await saving
  for (let i = 0; i < 8; i++) await Promise.resolve()
  assert.equal(drawer.loadingDetail.value, true)
  assert.equal(drawer.priorityPendingSources.value.has('s1'), false)
  drawer.openEdit()
  assert.equal(drawer.editDialogVisible.value, false)
  assert.ok(notices.some(([text, color]) => String(text).includes('详情刷新中') && color === 'warning'))
  get.resolve({ data: { ...source, priority: 2 } })
  for (let i = 0; i < 8; i++) await Promise.resolve()
  assert.equal(drawer.loadingDetail.value, false)
  drawer.openEdit()
  assert.equal(drawer.editDialogVisible.value, true)
  assert.equal(drawer.editForm.value.priority, 2)
})

test('R16 E-2 Dashboard warns when public subscriptions have no configured host', async () => {
  const dashboard = await (await import('node:fs/promises')).readFile(
    new URL('../src/pages/Dashboard.vue', import.meta.url), 'utf8',
  )
  const subscriptions = await (await import('node:fs/promises')).readFile(
    new URL('../src/components/DashboardSubscriptions.vue', import.meta.url), 'utf8',
  )
  assert.match(dashboard, /computed\(\(\) => linkMode\.value === 'public' && extAccessReady\.value && !publicHost\.value\.trim\(\)\)/)
  assert.match(dashboard, /:public-missing="publicMissing"/)
  assert.match(subscriptions, /publicMissing\?: boolean/)
  assert.match(subscriptions, /<v-alert v-if="publicMissing"[^>]*>[\s\S]*?未配置公网域名，公网订阅链接不可用；请先填写并保存公网域名，或切换到局域网。/)
  assert.match(subscriptions, /:disabled="exportReady === false \|\| publicMissing"/)
})

test('E-1 Config disables all editing controls while loading', () => {
  const config = src('pages/Config.vue')
  assert.equal((config.match(/:disabled="!configLoaded \|\| loading"/g) ?? []).length, 11)
  assert.match(config, /function setDistBool\(k: string, v: boolean\) \{\s*if \(!configLoaded\.value \|\| loading\.value\) return/)
  assert.match(config, /function confirmPlaintext\(\) \{\s*if \(!configLoaded\.value \|\| loading\.value\) \{ showPlainWarn\.value = false; return \}/)
})

test('E-3 router recovery recognizes Vite CSS preload failures', () => {
  const router = src('router/index.ts')
  const m = router.match(/if \(!\/(.+)\/i\.test\(String\(error\)\)\)/)
  assert.ok(m, 'router onError regex not found')
  const re = new RegExp(m[1], 'i')
  assert.match('Unable to preload CSS for /assets/x.css', re)
  assert.doesNotMatch('some other error', re)
})

test('E-5 CFQuotaCard uses unique account ids for duplicate names', async () => {
  const accounts = ref([{id:'a',name:'same',enabled:true},{id:'b',name:'same',enabled:true}])
  const card = setup(block(src('components/CFQuotaCard.vue'),'const accounts','onMounted('),
    'loadWithRetry,rows',{
      onUnmounted:()=>{},defineExpose:()=>{},setInterval:()=>0,clearInterval:()=>{},
      getCFSummary:async()=>({data:{quota_daily:100,quota_total:100,probes_today:0}}),
      getCFAccounts:async()=>({data:{data:accounts.value}}),
      getAccountUsage:async id=>({data:{total_today:id==='a'?10:20}})
    })
  await card.loadWithRetry()
  assert.deepEqual(card.rows.value.map(r=>r.id).sort(),['a','b'])
  const template = src('components/CFQuotaCard.vue')
  assert.equal([...template.matchAll(/:key="r\.id"/g)].length,2)
})

test('theme startup reads are shared and tolerate disabled storage', () => {
  const main = src('main.ts')
  const settings = src('stores/settings.ts')
  const reader = block(settings, 'export function readTheme', 'export const useSettingsStore')
  assert.match(settings, /export const THEME_KEY = 'paily_theme'/)
  assert.doesNotMatch(main, /localStorage\.getItem/)
  assert.match(main, /defaultTheme:\s*readTheme\(\)/)
  assert.match(settings, /theme:\s*readTheme\(\)/)
  assert.doesNotMatch(settings.replace(reader, ''), /localStorage\.getItem/)
  const load = localStorage => setup(
    reader.replace(/^export /, ''), 'readTheme', { localStorage, THEME_KEY: 'paily_theme' },
  ).readTheme()
  for (const value of ['light', 'dark', '', 'system', null]) {
    assert.equal(load({ getItem: () => value }), value === 'dark' ? 'dark' : 'light')
  }
  assert.equal(load({ getItem() { throw new Error('blocked') } }), 'light')
  assert.equal(load(undefined), 'light')
})

test('R17 E-4 restoreSession clears both tokens when storage throws', () => {
  const auth = src('stores/auth.ts')
  assert.match(auth, /const ACCESS_TOKEN_KEY = 'paily_access_token'/)
  assert.match(auth, /const REFRESH_TOKEN_KEY = 'paily_refresh_token'/)
  const method = block(auth, 'restoreSession(): void {', '\n    },')
  const localStorage = {
    getItem() { throw new Error('storage unavailable') }
  }
  const { restoreSession } = setup(
    `const restoreSession = ({
${method}
    }
}).restoreSession`,
    'restoreSession',
    {
      localStorage,
      ACCESS_TOKEN_KEY: 'paily_access_token',
      REFRESH_TOKEN_KEY: 'paily_refresh_token'
    }
  )
  const state = { accessToken: String.fromCharCode(115,116,97,108,101,45,97,99,99,101,115,115), refreshToken: String.fromCharCode(115,116,97,108,101,45,114,101,102,114,101,115,104) }
  restoreSession.call(state)
  assert.equal(state.accessToken, '')
  assert.equal(state.refreshToken, '')
})

test('R17 E-4 restoreSession restores tokens by storage key', () => {
  const auth = src('stores/auth.ts')
  assert.match(auth, /const ACCESS_TOKEN_KEY = 'paily_access_token'/)
  assert.match(auth, /const REFRESH_TOKEN_KEY = 'paily_refresh_token'/)
  const method = block(auth, 'restoreSession(): void {', '\n    },')
  const values = {
    paily_access_token: String.fromCharCode(114,101,115,116,111,114,101,100,45,97,99,99,101,115,115),
    paily_refresh_token: String.fromCharCode(114,101,115,116,111,114,101,100,45,114,101,102,114,101,115,104)
  }
  const keys = []
  const localStorage = {
    getItem(key) {
      keys.push(key)
      return values[key]
    }
  }
  const { restoreSession } = setup(
    `const restoreSession = ({
${method}
    }
}).restoreSession`,
    'restoreSession',
    {
      localStorage,
      ACCESS_TOKEN_KEY: 'paily_access_token',
      REFRESH_TOKEN_KEY: 'paily_refresh_token'
    }
  )
  const state = { accessToken: String.fromCharCode(115,116,97,108,101,45,97,99,99,101,115,115), refreshToken: String.fromCharCode(115,116,97,108,101,45,114,101,102,114,101,115,104) }
  restoreSession.call(state)
  assert.equal(state.accessToken, 'restored-access')
  assert.equal(state.refreshToken, 'restored-refresh')
  assert.deepEqual(keys, ['paily_access_token', 'paily_refresh_token'])
})

test('cross-tab logout sync clears memory and bumps session', () => {
  const auth = src('stores/auth.ts')
  const method = block(auth, 'syncFromStorage(): void {', '\n    },')
  const values = {}
  const localStorage = { getItem: key => values[key] ?? null }
  const kAccess = 'test-access-key', kRefresh = 'test-refresh-key'
  const { syncFromStorage } = setup(
    `const syncFromStorage = ({
${method}
    }
}).syncFromStorage`,
    'syncFromStorage',
    { localStorage, ACCESS_TOKEN_KEY: kAccess, REFRESH_TOKEN_KEY: kRefresh }
  )
  const state = { session: 3, accessToken: String.fromCharCode(111,108,100,45,97,99,99,101,115,115), refreshToken: String.fromCharCode(111,108,100,45,114,101,102,114,101,115,104) }
  values[kAccess] = 'new-access'; values[kRefresh] = 'new-refresh'
  syncFromStorage.call(state)
  assert.deepEqual([state.session, state.accessToken, state.refreshToken], [4, 'new-access', 'new-refresh'])
  values[kAccess] = null
  syncFromStorage.call(state)
  assert.deepEqual([state.session, state.accessToken, state.refreshToken], [5, '', ''])
  const main = src('main.ts')
  assert.match(main, /window\.addEventListener\('storage'/)
  assert.match(main, /AUTH_STORAGE_KEYS/)
})

test('listRequest restores pageSize on failed page-size change', () => {
  const s = src('utils/listRequest.ts').replace(/^import.*$/m, '').replace('export function', 'function')
  const { useListRequest } = setup(s, 'useListRequest', { ref })
  const page = ref(1), size = ref(20)
  const list = useListRequest()
  list.bindPage(page, size)
  size.value = 50
  const first = list.begin(1)
  list.commit(first); list.finish(first)
  page.value = 2; size.value = 100
  const failed = list.begin(2)
  list.fail(failed); list.finish(failed)
  assert.equal(page.value, 1)
  assert.equal(size.value, 50)
  for (const name of ['Nodes', 'Sources', 'Sponsors']) {
    assert.match(src('pages/' + name + '.vue'), /bindPage\(page, pageSize\)/)
  }
})

test('subscription proxy access logs omit query arguments', () => {
  const conf = readFileSync(new URL('../nginx.conf', import.meta.url), 'utf8').replaceAll('\r\n', '\n')
  const fmt = block(conf, 'log_format subscription_no_args', ';\n\nserver')
  assert.match(fmt, /\$uri/)
  assert.doesNotMatch(fmt, /\$args\b|\$request\b/)
  // One anchored regex location covers all three subscription paths
  // (and case variants); unanchored prefix locations also proxied
  // /clashXYZ and /clash/foo to core (reaudit5 cross-review L14).
  assert.match(conf, /location ~\* \^\/\(clash\|singbox\|base64\)\/\?\$ \{[^}]*access_log[^;]*subscription_no_args/)
  assert.doesNotMatch(conf, /location \/(clash|singbox|base64)\s*\{/)
})

test('saving states lock account, token and quota views', () => {
  const cf = src('pages/CFPanel.vue')
  assert.match(cf, /v-model="form\.name"[^>]*:disabled="saving"/)
  assert.match(cf, /v-model="tokenInput"[\s\S]{0,300}?:disabled="tokenSaving"/)
  assert.match(src('components/CFQuotaCard.vue'), /Math\.max\(0, quotaPerAccount - r\.used\)/)
})

test('Nodes and Dashboard refresh source data after quick drawer changes', () => {
  for (const name of ['Nodes', 'Dashboard']) {
    const s = src('pages/' + name + '.vue')
    assert.match(s, /addEventListener\('paily-entity-changed'/)
    assert.match(s, /removeEventListener\('paily-entity-changed'/)
    assert.match(s, /detail\?\.kind === 'source'/)
  }
})

test('UI-2 failed tag switch rolls back filter and page', async () => {
  const s = src('components/NodeDetailDrawer.vue')
  // Execute the loader with a failing API after a successful A page 2.
  let fail = false
  const e = setup(
    block(s, 'const initialChecks', 'async function loadInitialChecks') +
      block(s, 'async function loadInitialChecks', 'async function loadDeepChecks'),
    'initialChecks,initialPage,initialTagFilter,displayedInitialPage,displayedInitialTag,loadInitialChecks',
    {
      props: { nodeId: 'n1' },
      getInitialChecks: async () => {
        if (fail) throw new Error('boom')
        return { data: { data: [{ id: 1 }], pagination: { total: 40 } } }
      },
      notify() {}, errMsg: String,
    },
  )
  e.initialTagFilter.value = 'A'
  await e.loadInitialChecks(2)
  assert.equal(e.displayedInitialTag.value, 'A')
  assert.equal(e.initialPage.value, 2)
  // Switch to B page 1, request fails: filter and page return to A/2.
  fail = true
  e.initialTagFilter.value = 'B'
  await e.loadInitialChecks(1)
  assert.equal(e.initialTagFilter.value, 'A')
  assert.equal(e.initialPage.value, 2)
  // Clearing the tag and failing likewise restores A.
  e.initialTagFilter.value = ''
  await e.loadInitialChecks(1)
  assert.equal(e.initialTagFilter.value, 'A')
  assert.match(s, /deepTagFilter\.value = displayedDeepTag\.value/)
})

test('UI-3 quick open canonicalizes UUID case', () => {
  const s = src('components/QuickOpenDrawer.vue')
  const e = setup(block(s, 'const type', 'function openSourceFromNode'),
    'uuid,type,activeSourceId,activeNodeId,sourceDrawerVisible,nodeDrawerVisible,errorMsg,open,menuOpen',
    { watch() {}, nextTick: fn => fn() })
  e.type.value = 'source'
  // Force a letter so even an all-digit random value tests case conversion.
  const sourceId = 'a' + crypto.randomUUID().slice(1)
  e.uuid.value = sourceId.toUpperCase()
  e.open()
  assert.equal(e.activeSourceId.value, sourceId)
  assert.equal(e.sourceDrawerVisible.value, true)
})

test('UI-4 nodes page refreshes on source drawer update', () => {
  const s = src('pages/Nodes.vue')
  const drawer = block(s, '<SourceDetailDrawer', '/>')
  assert.match(drawer, /@updated="fetchNodes\(\)"/)
  assert.match(drawer, /@deleted="fetchNodes\(\)"/)
})

test('UI-5 remaining quota unknown when any usage missing', () => {
  const s = src('pages/CFPanel.vue')
  const code = block(s, 'const remainingQuota', 'async function checkAll')
  const mk = (partial, known, sum) => setup(code, 'remainingQuota', {
    computed,
    accountsLoaded: ref(true), summaryLoaded: ref(true), zeroQuota: ref(false),
    summary: ref({ probes_today: 123 }), quotaTotal: ref(100000),
    poolUsage: ref({ partial, known, sum, enabled: 1 }),
    haveUsage: ref(known > 0),
  }).remainingQuota.value
  assert.equal(mk(true, 0, 0), null) // all missing: not 100000-123
  assert.equal(mk(true, 1, 500), null) // partial
  assert.equal(mk(false, 1, 0), 100000) // real zero usage
  assert.equal(mk(false, 1, 123), 99877)
})

test('UI-6 alive ratio unknown until counts known', () => {
  const s = src('pages/Dashboard.vue')
  const code = block(s, 'const aliveRatio', 'const trafficSplit')
  const mk = (totalNodes, aliveNodes) => setup(code, 'aliveRatio,ratioColor', {
    computed, stats: ref({ totalNodes, aliveNodes }),
  })
  assert.equal(mk(null, null).aliveRatio.value, null) // stats load failed
  assert.equal(mk(0, 0).aliveRatio.value, null) // genuinely empty pool
  assert.equal(mk(10, 0).aliveRatio.value, 0) // all dead is a real 0%
  assert.equal(mk(10, 0).ratioColor.value, 'error')
  assert.equal(mk(10, 8).aliveRatio.value, 80)
  const card = src('components/DashboardTraffic.vue')
  assert.match(card, /aliveRatio == null \? '—'/)
  assert.match(card, /stats\.aliveNodes \?\? '—'/)
})

test('batched UI lows: stale/optimistic/retry guards present', () => {
  assert.match(src('components/SourceDetailDrawer.vue'), /currentDetail\.ignore_dead = val/)
  assert.match(src('components/SourceDetailDrawer.vue'), /加载详情失败/)
  assert.match(src('components/SourceDetailDrawer.vue'), /Promise\.allSettled\(pending\)/)
  assert.match(src('pages/Sponsors.vue'), /保存失败：' \+ errMsg\(e\)/)
  assert.doesNotMatch(src('pages/Sponsors.vue'), /fail\(token\)\s*\n\s*throw e/)
  assert.match(src('utils/listRequest.ts'), /pageRef\.value = requestedPage/)
  assert.match(src('utils/observabilityOptions.ts'), /minute: '2-digit'/)
  assert.match(src('pages/Dashboard.vue'), /Promise\.allSettled/)
  assert.match(src('pages/Filter.vue'), /previewNodesSeq\+\+/)
  assert.match(src('components/ExtAccessCard.vue'), /watch\(mode/)
  assert.match(src('components/ExtAccessCard.vue'), /:disabled="!info \|\| !!loadError"/)
  assert.match(src('pages/CFPanel.vue'), /summaryStale/)
  assert.match(src('pages/CFPanel.vue'), /removing\.has\(item\.id\)/)
  assert.match(src('pages/CFPanel.vue'), /qrDialog\.value = false/)
  assert.doesNotMatch(src('pages/Nodes.vue'), /fail\(token\)\s*\n\s*throw e/)
  assert.match(src('pages/Nodes.vue'), /Math\.round\(item\.latest_jitter_ms\)/)
  assert.match(src('pages/Logs.vue'), /checkLoaded/)
  assert.doesNotMatch(src('pages/Logs.vue'), /throw e/)
  assert.match(src('components/StatusTag.vue'), /exhausted: '配额耗尽'/)
  assert.match(src('components/ExprEditor.vue'), /name: 'Content'/)
  assert.match(src('pages/FormatConfigs.vue'), /有未保存修改/)
  assert.doesNotMatch(src('pages/FormatConfigs.vue'), /\.link-row/)
  assert.match(src('layouts/AdminLayout.vue'), /if \(!isDesktop\) drawer = false/)
})

test('node and source lists isolate expression mode and handle only the current error', async () => {
  for (const name of ['Nodes', 'Sources']) {
    const s = src('pages/' + name + '.vue')
    const code = block(s, 'const tableData', 'function handleFilter')
    const list = seqStub([pageRes([], 0), pageRes([], 0)])
    const advanced = seqStub([pageRes([], 0)])
    const warnings = [], notices = []
    let current = true
    const state = setup(code, 'filters,advancedMode,exprValue,fetch' + name, {
      useListRequest: () => ({ ...stubListRequest(), isCurrent: () => current }),
      ['get' + name]: async params => {
        if (list.calls.length >= 2) throw new Error('request failed')
        return list(params)
      }, ['search' + name]: advanced,
      console: { warn: (...args) => warnings.push(args) },
      notify: msg => notices.push(msg), errMsg: String,
    })
    const field = name === 'Nodes' ? 'region' : 'identifier'
    state.filters[field] = 'demo'
    state.advancedMode.value = true
    state.exprValue.value = ' true '
    const fetch = state['fetch' + name]
    await fetch()
    assert.equal(advanced.calls[0].expr, 'true')
    assert.equal(field in advanced.calls[0], false)
    state.exprValue.value = ''
    await fetch()
    assert.equal(list.calls[0][field], 'demo')
    state.exprValue.value = 'true'
    state.advancedMode.value = false
    await fetch()
    assert.equal(list.calls[1][field], 'demo')
    // The stub runs out of responses. A rejected refresh must be consumed.
    current = false
    await fetch()
    assert.equal(notices.length, 0)
    current = true
    await fetch()
    assert.equal(notices.length, 1)
    assert.equal(warnings.length, 1)
    assert.ok(warnings[0][1] instanceof Error)
  }
})

test('reaudit5 linkBase carries a specific bind address, not the panel hostname', () => {
  const code = src('utils/apiBase.ts').replaceAll('import.meta.env', 'env').replace(/^export /gm, '')
  const { linkBase } = setup(code, 'linkBase', {
    env: {}, window: { location: new URL('http://panel.example.invalid:21381/') },
  })
  assert.equal(linkBase(21380, false, '192.0.2.20'), 'http://192.0.2.20:21380')
  assert.equal(linkBase(21380, false, '[2001:db8::20]'), 'http://[2001:db8::20]:21380')
  assert.equal(linkBase(21380, false, '0.0.0.0'), 'http://panel.example.invalid:21380')
  assert.equal(linkBase(21380, false, '::'), 'http://panel.example.invalid:21380')
  assert.equal(linkBase(21380, false, 'localhost'), 'http://panel.example.invalid:21380')
  assert.equal(linkBase(21380, true, '192.0.2.20'), 'http://panel.example.invalid:21381')
})

test('reaudit5 Dashboard renders no subscription links until extaccess is ready', () => {
  const s = src('pages/Dashboard.vue')
  const code = block(s, 'const extToken', 'let extAccessSeq')
  const page = setup(code, 'subscriptions,extAccessReady,extToken,extRequireToken,linkMode,publicHost,lanBind', {
    linkBase: (port, viaUI, bind) => `http://${bind || 'panel.example.invalid'}:${port}`,
    formatPublicHostForUrl: h => h,
  })
  page.extToken.value = 'example'
  assert.deepEqual(page.subscriptions.value, []) // not ready: no stale-token links
  page.extAccessReady.value = true
  page.lanBind.value = '192.0.2.20'
  const target = new URL(page.subscriptions.value[0].url)
  assert.equal(target.origin, `http://${page.lanBind.value}:21380`)
  assert.equal(target.pathname, '/clash')
  assert.deepEqual([...target.searchParams], [['token', page.extToken.value]])
  page.linkMode.value = 'public' // publicMissing: no LAN links under a public label
  assert.deepEqual(page.subscriptions.value, [])
})

test('reaudit5 Sponsors preview invalidates on edit and on close', async () => {
  const s = src('pages/Sponsors.vue')
  const code = block(s, 'const tableData', 'const headers')
  const requests = []
  const page = setup(code, 'form,openCreate,closeForm,handlePreview,previewNodes,previewVisible', {
    useListRequest: stubListRequest,
    previewFilter: () => new Promise(resolve => requests.push(resolve)),
    getSponsors: async () => ({ data: { data: [], pagination: { total: 0 } } }),
    createSponsor: async () => {}, updateSponsor: async () => {}, deleteSponsor: async () => {},
    notify: () => {}, errMsg: e => e.message,
  })
  page.openCreate()
  page.form.filter_expr = 'true'
  const first = page.handlePreview()
  requests[0]({ data: { nodes: [{ id: 'n1' }] } })
  await first
  assert.equal(page.previewNodes.value.length, 1)
  page.form.filter_expr = 'false' // edit invalidates the old expression's matches
  assert.deepEqual(page.previewNodes.value, [])
  const second = page.handlePreview()
  page.closeForm() // late reply must not refill state after close
  requests[1]({ data: { nodes: [{ id: 'n2' }] } })
  await second
  assert.deepEqual(page.previewNodes.value, [])
  assert.equal(page.previewVisible.value, false)
})

test('reaudit5 empty copy is refused and empty links disable their copy button', async () => {
  const s = src('utils/clipboard.ts').replace('export async function', 'async function')
  const { copyText } = setup(s, 'copyText', {
    navigator: { clipboard: { writeText: async () => { throw new Error('must not be called') } } },
    window: { isSecureContext: true },
    document: { createElement: () => { throw new Error('must not be called') } },
  })
  assert.equal(await copyText(''), false)
  assert.match(src('pages/FormatConfigs.vue'), /:disabled="!extAccessReady \|\| !subUrls\[fmt\]"/)
})

test('reaudit5 CFPanel deactivate/checkAll are re-entry guarded', () => {
  const s = src('pages/CFPanel.vue')
  assert.match(s, /if \(deactivating\.value\) return/)
  assert.match(s, /reloadSeq\+\+[\s\S]*?accountsSeq\+\+[\s\S]*?usagesSeq\+\+/)
  assert.match(s, /if \(checkingAll\.value\) return/)
  assert.match(s, /:disabled="checkingAll"/)
})
