<template>
  <!-- Login Screen -->
  <div v-if="!loggedIn" class="login-wrap">
    <div class="login-card">
      <div class="brand-row">
        <div class="logo-badge">QM</div>
        <div>
          <h1>QuickMedia 管控平台</h1>
          <p>多节点集群 · 全协议监控 · 安全与录像治理</p>
        </div>
      </div>
      <form @submit.prevent="doLogin">
        <label>用户名</label>
        <input v-model="loginForm.username" placeholder="admin" required />
        <label>密码</label>
        <input v-model="loginForm.password" type="password" placeholder="默认 admin123" required />
        <p v-if="loginErr" class="err">{{ loginErr }}</p>
        <button class="btn primary full" type="submit" :disabled="loggingIn">
          {{ loggingIn ? '登录中…' : '登录管控平台' }}
        </button>
      </form>
      <div class="login-foot">Vue 3 + Go 单二进制 · 支持 SQLite / MySQL / TiDB</div>
    </div>
  </div>

  <!-- Main Console Layout -->
  <div v-else class="shell">
    <aside class="sidebar">
      <div class="side-brand">
        <span class="logo-badge">QM</span>
        <div>
          <strong>QuickMedia</strong>
          <small>管控平台 · {{ dbDriver.toUpperCase() }}</small>
        </div>
      </div>
      <nav class="side-nav">
        <button v-for="m in menus" :key="m.id" :class="{ active: activeTab === m.id }" @click="switchTab(m.id)">
          <span>{{ m.icon }}</span> {{ m.label }}
        </button>
      </nav>
      <div class="side-foot">
        <div class="user-pill">{{ me.username }} <span class="role">{{ me.role }}</span></div>
        <button class="btn ghost small" @click="logout">退出登录</button>
      </div>
    </aside>

    <div class="main">
      <header class="topbar">
        <div class="top-left">
          <h2>{{ currentMenu?.icon }} {{ currentMenu?.label }}</h2>
        </div>
        <div class="top-right">
          <label class="node-lbl">当前节点：</label>
          <select v-model.number="selectedNodeId" @change="refreshCurrentTab">
            <option v-for="n in nodes" :key="n.id" :value="n.id">
              {{ n.name }} ({{ n.endpoint }})
            </option>
          </select>
          <button class="btn ghost small" @click="refreshCurrentTab">↻ 刷新</button>
          <button class="btn primary small" @click="agentOpen = !agentOpen">🤖 AI 助手</button>
        </div>
      </header>

      <div class="content">
        <div v-if="toast" class="toast" :class="toastType">{{ toast }}</div>

        <!-- 1. Dashboard -->
        <section v-if="activeTab === 'dashboard'">
          <div class="kpi-grid">
            <div class="kpi"><small>集群节点 (在线/总数)</small><strong>{{ overview.online_nodes || 0 }} / {{ overview.total_nodes || 0 }}</strong></div>
            <div class="kpi"><small>活跃直播流</small><strong class="accent">{{ overview.active_paths || 0 }}</strong></div>
            <div class="kpi"><small>在线总观众数</small><strong class="green">{{ overview.total_viewers || 0 }}</strong></div>
            <div class="kpi"><small>最高磁盘配额水位</small><strong>{{ ((overview.disk_watermark || 0) * 100).toFixed(1) }}%</strong></div>
          </div>

          <div class="card">
            <div class="card-head">
              <h3>📈 实时流数与观众趋势（定时采集持久化）</h3>
              <span class="muted">每 10s 自动采集并落库 ({{ dbDriver }})</span>
            </div>
            <div ref="chartRef" class="chart-box"></div>
          </div>

          <div class="card">
            <div class="card-head"><h3>🌐 节点健康状态一览</h3></div>
            <table class="tbl">
              <thead><tr><th>节点名称</th><th>地址</th><th>区域</th><th>状态</th><th>延迟</th><th>活跃流</th><th>观众数</th><th>主机资源 (node_exporter)</th></tr></thead>
              <tbody>
                <tr v-for="n in overview.nodes || []" :key="n.id">
                  <td><strong>{{ n.name }}</strong></td>
                  <td><code>{{ n.endpoint }}</code></td>
                  <td>{{ n.region }}</td>
                  <td><span class="tag" :class="n.health?.online ? 'ok' : 'bad'">{{ n.health?.online ? '在线' : '离线' }}</span></td>
                  <td>{{ n.health?.latency_ms ?? '-' }} ms</td>
                  <td>{{ n.health?.active_paths ?? 0 }}</td>
                  <td>{{ n.health?.viewers ?? 0 }}</td>
                  <td>
                    <span v-if="n.health?.host?.available" class="muted">
                      Load {{ n.health.host.load1.toFixed(2) }} · 内存 {{ n.health.host.mem_used_pct.toFixed(0) }}% · 磁盘 {{ n.health.host.disk_used_pct.toFixed(0) }}%
                    </span>
                    <span v-else class="muted">未安装 node_exporter</span>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>

        <!-- 2. Nodes -->
        <section v-if="activeTab === 'nodes'">
          <div class="card">
            <div class="card-head"><h3>➕ 添加 QuickMedia 节点</h3></div>
            <div class="form-row">
              <input v-model="nodeForm.name" placeholder="节点名 如 edge-shanghai-1" />
              <input v-model="nodeForm.endpoint" placeholder="HTTP 地址 如 http://10.0.0.12:8080" />
              <input v-model="nodeForm.region" placeholder="区域 如 shanghai" />
              <input v-model="nodeForm.admin_token" placeholder="Admin Token (可选)" />
              <button class="btn primary" @click="addNode">添加节点</button>
            </div>
          </div>
          <div class="card">
            <div class="card-head"><h3>🖥️ 已纳管集群节点</h3></div>
            <table class="tbl">
              <thead><tr><th>ID</th><th>节点名</th><th>地址</th><th>区域</th><th>操作</th></tr></thead>
              <tbody>
                <tr v-for="n in nodes" :key="n.id">
                  <td>{{ n.id }}</td>
                  <td><strong>{{ n.name }}</strong></td>
                  <td><code>{{ n.endpoint }}</code></td>
                  <td>{{ n.region }}</td>
                  <td><button class="btn danger small" @click="delNode(n.id)">删除</button></td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>

        <!-- 3. Streams & Multi-Grid Player Wall -->
        <section v-if="activeTab === 'streams'">
          <div class="card">
            <div class="card-head">
              <h3>📺 多协议分屏监控墙</h3>
              <div class="btn-group">
                <button class="btn ghost small" :class="{ active: gridSize === 1 }" @click="gridSize = 1">1 画面</button>
                <button class="btn ghost small" :class="{ active: gridSize === 4 }" @click="gridSize = 4">4 宫格</button>
                <button class="btn ghost small" :class="{ active: gridSize === 9 }" @click="gridSize = 9">9 宫格</button>
                <select v-model="playProto" style="width:130px">
                  <option value="wsflv">WS-FLV</option>
                  <option value="hls">HLS</option>
                  <option value="whep">WebRTC WHEP</option>
                </select>
                <button class="btn ghost small" @click="stopAllWall">■ 清空画面</button>
              </div>
            </div>
            <div class="wall-grid" :style="{ gridTemplateColumns: `repeat(${Math.sqrt(gridSize)}, 1fr)` }">
              <div v-for="slot in gridSize" :key="slot" class="wall-cell">
                <video :id="'wall-v-' + slot" controls autoplay muted playsinline></video>
                <div class="wall-label">{{ wallSlots[slot - 1] || `窗口 ${slot}（点击下方流「上墙」播放）` }}</div>
              </div>
            </div>
          </div>

          <div class="card">
            <div class="card-head"><h3>📡 在线流列表（{{ streams.length }} 路）</h3></div>
            <table class="tbl">
              <thead><tr><th>流路径</th><th>轨道 / 编码</th><th>观众数</th><th>已接收字节</th><th>操作</th></tr></thead>
              <tbody>
                <tr v-if="!streams.length"><td colspan="5" class="muted" style="text-align:center">当前节点暂无在线流，请推流或在「拉流代理」添加任务</td></tr>
                <tr v-for="s in streams" :key="s.Name">
                  <td><code>{{ s.Name }}</code></td>
                  <td>{{ (s.Tracks || []).map((t: any) => t.Codec).join(', ') || '-' }}</td>
                  <td>{{ s.Subscribers ?? 0 }}</td>
                  <td>{{ formatBytes(s.BytesRead || s.BytesIn || 0) }}</td>
                  <td class="ops">
                    <button class="btn primary small" @click="playOnWall(s.Name)">▶ 上墙</button>
                    <button class="btn ghost small" @click="snapStream(s.Name)">📷 截图</button>
                    <button class="btn ghost small" @click="startRecord(s.Name)">⏺ 录像30s</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-if="snapUrl" class="card">
            <div class="card-head"><h3>📷 实时关键帧截图（KeyTap）</h3><button class="btn ghost small" @click="snapUrl = ''">关闭</button></div>
            <img :src="snapUrl" style="max-width:100%;max-height:360px;border-radius:8px;display:block" />
          </div>
        </section>

        <!-- 4. Pull Proxy & WebRTC WHIP Push -->
        <section v-if="activeTab === 'pulls'">
          <div class="card">
            <div class="card-head"><h3>🔗 新建持久拉流代理（RTSP / RTMP / SRT / RIST / UDP / GB28181）</h3></div>
            <div class="form-row">
              <input v-model="pullForm.path" placeholder="目标路径 如 live/cam1" />
              <input v-model="pullForm.source" style="flex:2" placeholder="源地址 如 rtsp://admin:pass@ip:554/stream 或 gb28181://..." />
              <button class="btn primary" @click="addPull(false)">创建拉流</button>
              <button class="btn ghost" @click="addPull(true)">▶ 创建并立即播放</button>
            </div>
            <table class="tbl" style="margin-top:14px">
              <thead><tr><th>路径</th><th>源地址</th><th>状态</th><th>操作</th></tr></thead>
              <tbody>
                <tr v-if="!pulls.length"><td colspan="4" class="muted" style="text-align:center">暂无持久拉流任务</td></tr>
                <tr v-for="p in pulls" :key="p.path">
                  <td><code>{{ p.path }}</code></td>
                  <td><code>{{ p.source }}</code></td>
                  <td>
                    <span class="tag" :class="(p.status || p.state) === 'running' ? 'ok' : 'warn'">{{ p.status || p.state || 'connecting' }}</span>
                    <div v-if="p.last_error" class="muted" style="font-size:11px;color:#fca5a5;margin-top:3px">{{ p.last_error }}</div>
                  </td>
                  <td class="ops">
                    <button class="btn primary small" @click="jumpAndPlay(p.path)">▶ 播放</button>
                    <button class="btn danger small" @click="delPull(p.path)">停止并删除</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div class="card">
            <div class="card-head"><h3>📹 浏览器 WebRTC WHIP 在线推流</h3></div>
            <div class="form-row">
              <input v-model="whipPath" placeholder="推流路径 如 live/browser1" />
              <button class="btn primary" @click="startWHIP" :disabled="whipActive">▶ 开启摄像头推流</button>
              <button class="btn danger" @click="stopWHIP" :disabled="!whipActive">■ 停止推流</button>
            </div>
            <video ref="whipVideoRef" autoplay muted playsinline style="width:100%;max-height:260px;background:#020617;border-radius:8px;margin-top:12px"></video>
          </div>
        </section>

        <!-- 5. Recordings, SceneCut & Quota -->
        <section v-if="activeTab === 'recordings'">
          <div class="card">
            <div class="card-head">
              <h3>💾 磁盘配额与智能场景切分</h3>
              <button class="btn ghost small" @click="pruneQuota">🧹 立即修剪配额</button>
            </div>
            <div class="form-row">
              <input v-model="scenePath" placeholder="场景切分路径 如 live/cam1" />
              <button class="btn primary small" @click="toggleSceneCut('start')">▶ 启动场景切分</button>
              <button class="btn danger small" @click="toggleSceneCut('stop')">■ 停止场景切分</button>
            </div>
            <pre v-if="quotaInfo" class="code-box">{{ JSON.stringify(quotaInfo, null, 2) }}</pre>
          </div>

          <div class="card">
            <div class="card-head"><h3>📼 MP4 录像点播列表（Range Seek）</h3></div>
            <table class="tbl">
              <thead><tr><th>文件名</th><th>大小</th><th>操作</th></tr></thead>
              <tbody>
                <tr v-if="!recordings.length"><td colspan="3" class="muted" style="text-align:center">暂无录像文件</td></tr>
                <tr v-for="r in recordings" :key="r.name">
                  <td><code>{{ r.name }}</code></td>
                  <td>{{ formatBytes(r.size || 0) }}</td>
                  <td><button class="btn primary small" @click="playVod(r.vod_url || ('/vod/' + r.name))">▶ 回放</button></td>
                </tr>
              </tbody>
            </table>
            <video v-if="vodUrl" :src="vodUrl" controls autoplay playsinline style="width:100%;max-height:340px;background:#000;border-radius:8px;margin-top:14px"></video>
          </div>
        </section>

        <!-- 6. Security & RBAC -->
        <section v-if="activeTab === 'security'">
          <div class="card">
            <div class="card-head"><h3>🛡️ 节点热更新安全策略（Token / IP-CIDR）</h3><button class="btn primary small" @click="saveSecurity">保存并热生效</button></div>
            <textarea v-model="securityJson" rows="10" class="json-edit"></textarea>
          </div>

          <div class="card">
            <div class="card-head"><h3>👥 平台 RBAC 用户管理</h3></div>
            <div class="form-row">
              <input v-model="userForm.username" placeholder="新用户名" />
              <input v-model="userForm.password" type="password" placeholder="密码" />
              <select v-model="userForm.role" style="width:140px">
                <option value="admin">admin (管理员)</option>
                <option value="operator">operator (运维)</option>
                <option value="viewer">viewer (只读)</option>
              </select>
              <button class="btn primary" @click="addUser">创建用户</button>
            </div>
            <table class="tbl" style="margin-top:14px">
              <thead><tr><th>ID</th><th>用户名</th><th>角色</th><th>操作</th></tr></thead>
              <tbody>
                <tr v-for="u in users" :key="u.id">
                  <td>{{ u.id }}</td>
                  <td><strong>{{ u.username }}</strong></td>
                  <td><span class="tag ok">{{ u.role }}</span></td>
                  <td><button v-if="u.username !== 'admin'" class="btn danger small" @click="delUser(u.id)">删除</button></td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>

        <!-- 7. Alerts & Audit -->
        <section v-if="activeTab === 'alerts'">
          <div class="card">
            <div class="card-head"><h3>🔔 告警中心</h3></div>
            <table class="tbl">
              <thead><tr><th>时间</th><th>节点</th><th>级别</th><th>内容</th><th>状态</th></tr></thead>
              <tbody>
                <tr v-if="!alerts.length"><td colspan="5" class="muted" style="text-align:center">暂无告警</td></tr>
                <tr v-for="a in alerts" :key="a.id">
                  <td>{{ formatTime(a.created_at) }}</td>
                  <td>{{ a.node_name }}</td>
                  <td><span class="tag" :class="a.level === 'critical' ? 'bad' : 'warn'">{{ a.level }}</span></td>
                  <td>{{ a.message }}</td>
                  <td>
                    <span v-if="a.resolved" class="muted">已确认</span>
                    <button v-else class="btn ghost small" @click="resolveAlert(a.id)">确认</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div class="card">
            <div class="card-head"><h3>📜 操作审计日志</h3></div>
            <table class="tbl">
              <thead><tr><th>时间</th><th>操作人</th><th>动作</th><th>目标</th><th>详情</th></tr></thead>
              <tbody>
                <tr v-for="l in audits" :key="l.id">
                  <td>{{ formatTime(l.created_at) }}</td>
                  <td><strong>{{ l.username }}</strong></td>
                  <td><code>{{ l.action }}</code></td>
                  <td><code>{{ l.target }}</code></td>
                  <td class="muted">{{ l.detail }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>
      </div>
    </div>

    <!-- AI Agent Slide-over Drawer (inspired by solargis_poc command-driven Agent) -->
    <aside v-if="agentOpen" class="agent-drawer">
      <div class="agent-head">
        <strong>🤖 QuickMedia AI 运维助手</strong>
        <div class="btn-group">
          <button class="btn ghost small" @click="agentShowCfg = !agentShowCfg">⚙️</button>
          <button class="btn ghost small" @click="agentOpen = false">✕</button>
        </div>
      </div>
      <div v-if="agentShowCfg" class="agent-cfg">
        <input v-model="agentCfg.llm_url" placeholder="可选 LLM URL (如 https://api.openai.com/v1/chat/completions)" />
        <input v-model="agentCfg.model" placeholder="模型名 (如 gpt-4o-mini / qwen2.5)" />
        <input v-model="agentCfg.llm_key" type="password" placeholder="API Key (留空则使用内置本地意图模式)" />
      </div>
      <div class="agent-chips">
        <button v-for="q in ['巡检集群', '查看在线流', '播放 live/cam1', '给 live/cam1 截图', '查看告警']" :key="q" class="chip" @click="sendAgentMsg(q)">{{ q }}</button>
      </div>
      <div class="agent-msgs">
        <div v-for="(m, idx) in agentMsgs" :key="idx" class="agent-msg" :class="m.role">
          <div class="agent-bubble">
            <div style="white-space:pre-wrap">{{ m.text }}</div>
            <div v-if="m.tools?.length" class="agent-tools">
              <span v-for="(t, ti) in m.tools" :key="ti" class="tag ok">🔧 {{ t.tool }}</span>
            </div>
          </div>
        </div>
      </div>
      <form class="agent-input" @submit.prevent="sendAgentMsg(agentInput)">
        <input v-model="agentInput" placeholder="输入运维指令，如：播放 live/cam1 或 拉流 rtsp://..." :disabled="agentBusy" />
        <button class="btn primary small" type="submit" :disabled="agentBusy">{{ agentBusy ? '…' : '发送' }}</button>
      </form>
    </aside>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, onMounted, nextTick } from 'vue'
import * as echarts from 'echarts'
import Hls from 'hls.js'
import mpegts from 'mpegts.js'
import { apiFetch, nodeProxy, getToken, setToken, type NodeItem, type UserInfo } from './api/client'

const menus = [
  { id: 'dashboard', icon: '📊', label: '总览大屏' },
  { id: 'nodes', icon: '🌐', label: '多节点集群' },
  { id: 'streams', icon: '📺', label: '实时流与分屏墙' },
  { id: 'pulls', icon: '🔗', label: '拉流代理 & 在线推流' },
  { id: 'recordings', icon: '📼', label: '录像点播 & 场景切分' },
  { id: 'security', icon: '🛡️', label: '安全治理 & RBAC' },
  { id: 'alerts', icon: '🔔', label: '告警与审计日志' }
]

const loggedIn = ref(!!getToken())
const loggingIn = ref(false)
const loginErr = ref('')
const loginForm = ref({ username: 'admin', password: '' })
const me = ref<{ username: string; role: string }>({ username: '', role: '' })
const dbDriver = ref('sqlite')

const activeTab = ref('dashboard')
const currentMenu = computed(() => menus.find(m => m.id === activeTab.value))
const toast = ref('')
const toastType = ref('ok')
function notify(msg: string, type: 'ok' | 'err' = 'ok') {
  toast.value = msg; toastType.value = type
  setTimeout(() => { if (toast.value === msg) toast.value = '' }, 3200)
}

const nodes = ref<NodeItem[]>([])
const selectedNodeId = ref<number>(0)
const selectedNode = computed(() => nodes.value.find(n => n.id === selectedNodeId.value))
const overview = ref<any>({})
const streams = ref<any[]>([])
const pulls = ref<any[]>([])
const recordings = ref<any[]>([])
const quotaInfo = ref<any>(null)
const securityJson = ref('{}')
const users = ref<UserInfo[]>([])
const alerts = ref<any[]>([])
const audits = ref<any[]>([])

const nodeForm = ref({ name: '', endpoint: '', region: 'default', admin_token: '' })
const pullForm = ref({ path: 'live/cam1', source: '' })
const userForm = ref({ username: '', password: '', role: 'operator' })
const scenePath = ref('live/cam1')
const snapUrl = ref('')
const vodUrl = ref('')

// Chart
const chartRef = ref<HTMLElement | null>(null)
let chartInst: echarts.ECharts | null = null

// Wall players
const gridSize = ref(4)
const playProto = ref('wsflv')
const wallSlots = ref<string[]>([])
let wallCursor = 0
const wallPlayers: Record<number, any> = {}

// WHIP
const whipPath = ref('live/browser1')
const whipActive = ref(false)
const whipVideoRef = ref<HTMLVideoElement | null>(null)
let whipPC: RTCPeerConnection | null = null
let whipStream: MediaStream | null = null

// AI Agent Drawer
const agentOpen = ref(false)
const agentShowCfg = ref(false)
const agentBusy = ref(false)
const agentInput = ref('')
const agentCfg = ref({ llm_url: '', llm_key: '', model: 'gpt-4o-mini' })
const agentMsgs = ref<Array<{ role: 'user' | 'assistant'; text: string; tools?: any[] }>>([
  { role: 'assistant', text: '你好！我是 QuickMedia AI 运维助手，支持巡检集群、查流、直接驱动分屏墙播放、抓拍截图、创建 RTSP 拉流与节点排空。' }
])

async function sendAgentMsg(text: string) {
  const q = text.trim()
  if (!q || agentBusy.value) return
  agentMsgs.value.push({ role: 'user', text: q })
  agentInput.value = ''
  agentBusy.value = true
  try {
    const res = await apiFetch<any>('/api/agent/chat', {
      method: 'POST',
      body: JSON.stringify({
        message: q,
        node_id: selectedNodeId.value,
        llm_url: agentCfg.value.llm_url,
        llm_key: agentCfg.value.llm_key,
        model: agentCfg.value.model
      })
    })
    agentMsgs.value.push({ role: 'assistant', text: res.reply || '已完成', tools: res.tool_calls })
    for (const cmd of res.commands || []) {
      if (cmd.node_id && cmd.node_id !== selectedNodeId.value) selectedNodeId.value = cmd.node_id
      if (cmd.type === 'switch_tab' && cmd.tab) {
        activeTab.value = cmd.tab
        await refreshCurrentTab()
      } else if (cmd.type === 'play_on_wall' && cmd.path) {
        if (cmd.proto) playProto.value = cmd.proto
        await jumpAndPlay(cmd.path)
      } else if (cmd.type === 'snap_stream' && cmd.path) {
        activeTab.value = 'streams'
        await refreshCurrentTab()
        snapStream(cmd.path)
      }
    }
  } catch (e: any) {
    agentMsgs.value.push({ role: 'assistant', text: '执行失败：' + e.message })
  } finally {
    agentBusy.value = false
  }
}

async function doLogin() {
  loggingIn.value = true; loginErr.value = ''
  try {
    const res = await apiFetch<{ token: string; user: UserInfo }>('/api/auth/login', {
      method: 'POST', body: JSON.stringify(loginForm.value)
    })
    setToken(res.token)
    me.value = { username: res.user.username, role: res.user.role }
    loggedIn.value = true
    await initConsole()
  } catch (e: any) {
    loginErr.value = e.message || '登录失败'
  } finally {
    loggingIn.value = false
  }
}

function logout() {
  stopAllWall(); stopWHIP(); setToken(''); loggedIn.value = false
}

async function initConsole() {
  try {
    const info = await apiFetch<{ sub: string; role: string }>('/api/auth/me')
    me.value = { username: info.sub, role: info.role }
    nodes.value = await apiFetch<NodeItem[]>('/api/nodes') || []
    if (nodes.value.length && !selectedNodeId.value) selectedNodeId.value = nodes.value[0].id
    await refreshCurrentTab()
  } catch (e: any) {
    if (String(e.message).includes('过期')) logout()
  }
}

function switchTab(id: string) {
  activeTab.value = id
  refreshCurrentTab()
}

async function refreshCurrentTab() {
  try {
    if (activeTab.value === 'dashboard') {
      overview.value = await apiFetch('/api/overview')
      dbDriver.value = overview.value.db_driver || 'sqlite'
      const metrics = await apiFetch<any[]>('/api/metrics?limit=40') || []
      await nextTick()
      renderChart(metrics)
    } else if (activeTab.value === 'nodes') {
      nodes.value = await apiFetch<NodeItem[]>('/api/nodes') || []
    } else if (activeTab.value === 'streams' && selectedNodeId.value) {
      const res = await nodeProxy<any>(selectedNodeId.value, '/api/v1/paths')
      streams.value = Array.isArray(res) ? res : (res?.paths || [])
    } else if (activeTab.value === 'pulls' && selectedNodeId.value) {
      const res = await nodeProxy<any>(selectedNodeId.value, '/api/v1/pulls')
      pulls.value = Array.isArray(res) ? res : (res?.pulls || [])
    } else if (activeTab.value === 'recordings' && selectedNodeId.value) {
      const rec = await nodeProxy<any>(selectedNodeId.value, '/api/v1/recordings')
      recordings.value = rec?.recordings || []
      quotaInfo.value = await nodeProxy<any>(selectedNodeId.value, '/api/v1/quota').catch(() => null)
    } else if (activeTab.value === 'security') {
      users.value = await apiFetch<UserInfo[]>('/api/users') || []
      if (selectedNodeId.value) {
        const sec = await nodeProxy<any>(selectedNodeId.value, '/api/v1/security').catch(() => ({}))
        securityJson.value = JSON.stringify(sec, null, 2)
      }
    } else if (activeTab.value === 'alerts') {
      alerts.value = await apiFetch<any[]>('/api/alerts') || []
      audits.value = await apiFetch<any[]>('/api/audits') || []
    }
  } catch (e: any) {
    notify(e.message || '请求失败', 'err')
  }
}

function renderChart(metrics: any[]) {
  if (!chartRef.value) return
  if (!chartInst) chartInst = echarts.init(chartRef.value)
  chartInst.setOption({
    backgroundColor: 'transparent',
    tooltip: { trigger: 'axis' },
    legend: { data: ['活跃流数', '在线观众'], textStyle: { color: '#94a3b8' } },
    grid: { left: 40, right: 20, top: 36, bottom: 28 },
    xAxis: { type: 'category', data: metrics.map(m => formatTime(m.collected_at)), axisLabel: { color: '#94a3b8' } },
    yAxis: { type: 'value', axisLabel: { color: '#94a3b8' }, splitLine: { lineStyle: { color: 'rgba(148,163,184,0.12)' } } },
    series: [
      { name: '活跃流数', type: 'line', smooth: true, data: metrics.map(m => m.active_paths), itemStyle: { color: '#38bdf8' } },
      { name: '在线观众', type: 'line', smooth: true, data: metrics.map(m => m.total_viewers), itemStyle: { color: '#34d399' } }
    ]
  })
}

async function addNode() {
  if (!nodeForm.value.name || !nodeForm.value.endpoint) return notify('请填写节点名和地址', 'err')
  await apiFetch('/api/nodes', { method: 'POST', body: JSON.stringify(nodeForm.value) })
  nodeForm.value = { name: '', endpoint: '', region: 'default', admin_token: '' }
  notify('节点已添加')
  await refreshCurrentTab()
}
async function delNode(id: number) {
  await apiFetch(`/api/nodes/${id}`, { method: 'DELETE' })
  notify('节点已删除')
  await refreshCurrentTab()
}

async function playOnWall(streamPath: string) {
  const node = selectedNode.value
  if (!node) return
  const slot = (wallCursor % gridSize.value) + 1
  wallCursor++
  stopWallSlot(slot)
  wallSlots.value[slot - 1] = `${streamPath} (${playProto.value.toUpperCase()})`
  const v = document.getElementById('wall-v-' + slot) as HTMLVideoElement | null
  if (!v) return
  const base = node.endpoint.replace(/\/+$/, '')
  const wsBase = base.replace(/^http/, 'ws')
  if (playProto.value === 'wsflv' && mpegts.getFeatureList().mseLivePlayback) {
    const p = mpegts.createPlayer({ type: 'flv', isLive: true, url: `${wsBase}/${streamPath}.flv` })
    p.attachMediaElement(v); p.load(); p.play()
    wallPlayers[slot] = { destroy: () => p.destroy() }
  } else if (playProto.value === 'hls' && Hls.isSupported()) {
    const h = new Hls({ lowLatencyMode: true })
    h.loadSource(`${base}/live/${streamPath}/index.m3u8`); h.attachMedia(v)
    wallPlayers[slot] = { destroy: () => h.destroy() }
  } else if (playProto.value === 'whep') {
    const pc = new RTCPeerConnection()
    pc.addTransceiver('video', { direction: 'recvonly' })
    pc.addTransceiver('audio', { direction: 'recvonly' })
    pc.ontrack = e => { v.srcObject = e.streams[0] }
    const offer = await pc.createOffer()
    await pc.setLocalDescription(offer)
    const r = await fetch(`${base}/whep?path=${encodeURIComponent(streamPath)}`, {
      method: 'POST', headers: { 'Content-Type': 'application/sdp' }, body: offer.sdp
    })
    await pc.setRemoteDescription({ type: 'answer', sdp: await r.text() })
    wallPlayers[slot] = { destroy: () => pc.close() }
  }
}
function stopWallSlot(slot: number) {
  if (wallPlayers[slot]) { try { wallPlayers[slot].destroy() } catch {} delete wallPlayers[slot] }
  const v = document.getElementById('wall-v-' + slot) as HTMLVideoElement | null
  if (v) { v.pause(); v.srcObject = null; v.removeAttribute('src'); v.load() }
}
function stopAllWall() {
  for (let i = 1; i <= 9; i++) stopWallSlot(i)
  wallSlots.value = []; wallCursor = 0
}

function snapStream(path: string) {
  if (!selectedNode.value) return
  snapUrl.value = `${selectedNode.value.endpoint}/api/v1/snap?path=${encodeURIComponent(path)}&t=${Date.now()}`
}
async function startRecord(path: string) {
  await nodeProxy(selectedNodeId.value, `/api/v1/recordings/start?path=${encodeURIComponent(path)}&duration=30s`, { method: 'POST' })
  notify(`已开始为 ${path} 录制 30 秒 MP4`)
}

async function addPull(andPlay = false) {
  if (!pullForm.value.path || !pullForm.value.source) return notify('请填写路径与源地址', 'err')
  await nodeProxy(selectedNodeId.value, '/api/v1/pulls', { method: 'POST', body: JSON.stringify(pullForm.value) })
  notify('拉流代理已创建')
  if (andPlay) {
    await jumpAndPlay(pullForm.value.path)
  } else {
    await refreshCurrentTab()
  }
}
async function jumpAndPlay(streamPath: string) {
  activeTab.value = 'streams'
  await refreshCurrentTab()
  await nextTick()
  await playOnWall(streamPath)
}
async function delPull(path: string) {
  await nodeProxy(selectedNodeId.value, `/api/v1/pulls/${encodeURIComponent(path)}`, { method: 'DELETE' })
  notify('拉流代理已停止')
  await refreshCurrentTab()
}

async function startWHIP() {
  if (!selectedNode.value) return
  try {
    whipStream = await navigator.mediaDevices.getUserMedia({ video: true, audio: true })
    if (whipVideoRef.value) whipVideoRef.value.srcObject = whipStream
    whipPC = new RTCPeerConnection()
    whipStream.getTracks().forEach(t => whipPC!.addTrack(t, whipStream!))
    const offer = await whipPC.createOffer()
    await whipPC.setLocalDescription(offer)
    const r = await fetch(`${selectedNode.value.endpoint}/whip?path=${encodeURIComponent(whipPath.value)}`, {
      method: 'POST', headers: { 'Content-Type': 'application/sdp' }, body: offer.sdp
    })
    if (!r.ok) throw new Error(`HTTP ${r.status}`)
    await whipPC.setRemoteDescription({ type: 'answer', sdp: await r.text() })
    whipActive.value = true
    notify('WebRTC WHIP 推流已启动')
  } catch (e: any) {
    stopWHIP(); notify('WHIP 推流失败: ' + e.message, 'err')
  }
}
function stopWHIP() {
  if (whipPC) { whipPC.close(); whipPC = null }
  if (whipStream) { whipStream.getTracks().forEach(t => t.stop()); whipStream = null }
  if (whipVideoRef.value) whipVideoRef.value.srcObject = null
  whipActive.value = false
}

async function toggleSceneCut(action: 'start' | 'stop') {
  await nodeProxy(selectedNodeId.value, `/api/v1/scenecut/${scenePath.value}?action=${action}`, { method: 'POST' })
  notify(`场景切分已 ${action}`)
}
async function pruneQuota() {
  await nodeProxy(selectedNodeId.value, '/api/v1/quota', { method: 'POST' })
  notify('已触发磁盘配额修剪')
  await refreshCurrentTab()
}
function playVod(pathOrUrl: string) {
  if (!selectedNode.value) return
  vodUrl.value = /^https?:/i.test(pathOrUrl) ? pathOrUrl : selectedNode.value.endpoint + pathOrUrl
}

async function saveSecurity() {
  await nodeProxy(selectedNodeId.value, '/api/v1/security', { method: 'PUT', body: securityJson.value })
  notify('安全策略已热更新生效')
}
async function addUser() {
  await apiFetch('/api/users', { method: 'POST', body: JSON.stringify(userForm.value) })
  userForm.value = { username: '', password: '', role: 'operator' }
  notify('用户已创建')
  await refreshCurrentTab()
}
async function delUser(id: number) {
  await apiFetch(`/api/users/${id}`, { method: 'DELETE' })
  notify('用户已删除')
  await refreshCurrentTab()
}
async function resolveAlert(id: number) {
  await apiFetch(`/api/alerts/${id}/resolve`, { method: 'POST' })
  notify('告警已确认')
  await refreshCurrentTab()
}

function formatBytes(b: number) {
  if (b < 1024) return b + ' B'
  if (b < 1048576) return (b / 1024).toFixed(1) + ' KB'
  return (b / 1048576).toFixed(2) + ' MB'
}
function formatTime(s: string) {
  if (!s) return '-'
  const d = new Date(s)
  return isNaN(d.getTime()) ? s : d.toLocaleTimeString()
}

onMounted(() => { if (loggedIn.value) initConsole() })
</script>

<style>
:root { --bg:#070b14; --bg2:#0f172a; --card:rgba(30,41,59,0.75); --border:rgba(148,163,184,0.18); --text:#e2e8f0; --muted:#94a3b8; --accent:#38bdf8; --green:#34d399; --red:#f87171; }
* { box-sizing:border-box; margin:0; padding:0; }
html { color-scheme:dark; }
body { font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"PingFang SC",sans-serif; background:var(--bg); color:var(--text); }
.logo-badge { width:34px; height:34px; border-radius:9px; display:grid; place-items:center; background:linear-gradient(135deg,#38bdf8,#818cf8); color:#070b14; font-weight:900; flex:none; }
.login-wrap { min-height:100vh; display:grid; place-items:center; padding:24px; background:radial-gradient(ellipse at top,rgba(56,189,248,0.16),transparent 60%); }
.login-card { width:100%; max-width:400px; background:var(--bg2); border:1px solid var(--border); border-radius:16px; padding:30px; }
.brand-row { display:flex; align-items:center; gap:12px; margin-bottom:22px; }
.brand-row h1 { font-size:20px; color:#fff; }
.brand-row p { font-size:12.5px; color:var(--muted); margin-top:2px; }
.login-card label { display:block; font-size:12.5px; color:var(--muted); margin:12px 0 6px; }
.login-card input, .form-row input, .form-row select, .topbar select, .card select { width:100%; background:#070b14; color:#fff; border:1px solid var(--border); border-radius:8px; padding:9px 12px; font-size:13.5px; outline:none; }
.login-card input:focus, .form-row input:focus { border-color:var(--accent); }
.login-foot { text-align:center; font-size:12px; color:var(--muted); margin-top:18px; }
.err { color:var(--red); font-size:13px; margin-top:10px; }

.shell { display:flex; min-height:100vh; }
.sidebar { width:235px; background:var(--bg2); border-right:1px solid var(--border); display:flex; flex-direction:column; padding:18px 14px; flex:none; }
.side-brand { display:flex; align-items:center; gap:10px; padding:4px 6px 18px; border-bottom:1px solid var(--border); }
.side-brand strong { display:block; font-size:16px; color:#fff; }
.side-brand small { font-size:11.5px; color:var(--accent); }
.side-nav { display:flex; flex-direction:column; gap:5px; margin-top:14px; flex:1; }
.side-nav button { text-align:left; background:transparent; border:1px solid transparent; color:var(--muted); padding:10px 12px; border-radius:9px; font-size:13.8px; cursor:pointer; display:flex; align-items:center; gap:9px; }
.side-nav button:hover { background:rgba(255,255,255,0.05); color:#fff; }
.side-nav button.active { background:rgba(56,189,248,0.14); color:var(--accent); border-color:rgba(56,189,248,0.3); font-weight:600; }
.side-foot { border-top:1px solid var(--border); padding-top:14px; display:flex; justify-content:space-between; align-items:center; }
.user-pill { font-size:13px; font-weight:600; }
.role { font-size:11px; color:var(--accent); background:rgba(56,189,248,0.12); padding:2px 6px; border-radius:999px; margin-left:4px; }

.main { flex:1; display:flex; flex-direction:column; min-width:0; }
.topbar { height:60px; border-bottom:1px solid var(--border); background:rgba(7,11,20,0.85); backdrop-filter:blur(10px); padding:0 24px; display:flex; align-items:center; justify-content:space-between; position:sticky; top:0; z-index:20; }
.topbar h2 { font-size:17px; color:#fff; }
.top-right { display:flex; align-items:center; gap:10px; }
.top-right select { width:260px; padding:6px 10px; }
.node-lbl { font-size:13px; color:var(--muted); }
.content { padding:22px 24px 60px; max-width:1360px; width:100%; }

.kpi-grid { display:grid; grid-template-columns:repeat(auto-fit,minmax(210px,1fr)); gap:14px; margin-bottom:20px; }
.kpi { background:var(--card); border:1px solid var(--border); border-radius:12px; padding:18px 20px; }
.kpi small { color:var(--muted); font-size:12.5px; display:block; margin-bottom:6px; }
.kpi strong { font-size:26px; color:#fff; }
.kpi strong.accent { color:var(--accent); }
.kpi strong.green { color:var(--green); }

.card { background:var(--card); border:1px solid var(--border); border-radius:14px; padding:20px; margin-bottom:20px; }
.card-head { display:flex; justify-content:space-between; align-items:center; gap:10px; flex-wrap:wrap; margin-bottom:14px; }
.card-head h3 { font-size:15.5px; color:#fff; }
.chart-box { width:100%; height:260px; }
.form-row { display:flex; gap:10px; flex-wrap:wrap; align-items:center; }
.form-row input { flex:1; min-width:170px; }
.btn { border:1px solid transparent; border-radius:8px; padding:9px 16px; font-size:13.5px; font-weight:600; cursor:pointer; }
.btn.small { padding:5px 11px; font-size:12.5px; }
.btn.full { width:100%; margin-top:16px; }
.btn.primary { background:linear-gradient(135deg,#0284c7,#4f46e5); color:#fff; }
.btn.ghost { background:rgba(255,255,255,0.05); border-color:var(--border); color:var(--text); }
.btn.ghost.active { border-color:var(--accent); color:var(--accent); }
.btn.danger { background:rgba(248,113,113,0.16); border-color:rgba(248,113,113,0.4); color:#fca5a5; }
.btn-group { display:flex; gap:8px; align-items:center; flex-wrap:wrap; }

.tbl { width:100%; border-collapse:collapse; font-size:13.2px; }
.tbl th, .tbl td { border-bottom:1px solid var(--border); padding:10px 12px; text-align:left; }
.tbl th { color:var(--muted); font-weight:600; }
.tbl code { color:#7dd3fc; background:#1e293b; padding:2px 6px; border-radius:4px; font-size:12px; }
.ops { display:flex; gap:6px; flex-wrap:wrap; }
.tag { font-size:11.5px; padding:2px 9px; border-radius:999px; font-weight:600; }
.tag.ok { background:rgba(52,211,153,0.15); color:var(--green); }
.tag.bad { background:rgba(248,113,113,0.15); color:var(--red); }
.tag.warn { background:rgba(251,191,36,0.15); color:#fbbf24; }
.muted { color:var(--muted); font-size:12.5px; }

.wall-grid { display:grid; gap:10px; }
.wall-cell { background:#020617; border:1px solid var(--border); border-radius:8px; overflow:hidden; position:relative; }
.wall-cell video { width:100%; height:200px; object-fit:contain; display:block; background:#000; }
.wall-label { font-size:11.5px; color:var(--muted); padding:5px 10px; background:rgba(15,23,42,0.9); border-top:1px solid var(--border); }
.json-edit, .code-box { width:100%; background:#070b14; color:#cbd5e1; border:1px solid var(--border); border-radius:8px; padding:12px; font-family:ui-monospace,Consolas,monospace; font-size:12.5px; margin-top:10px; overflow-x:auto; }
.toast { padding:10px 14px; border-radius:8px; margin-bottom:16px; font-size:13px; }
.toast.ok { background:rgba(52,211,153,0.15); border:1px solid rgba(52,211,153,0.35); color:var(--green); }
.toast.err { background:rgba(248,113,113,0.15); border:1px solid rgba(248,113,113,0.35); color:#fca5a5; }
.agent-drawer { position:fixed; top:0; right:0; width:380px; max-width:95vw; height:100vh; background:var(--bg2); border-left:1px solid var(--border); z-index:80; display:flex; flex-direction:column; box-shadow:-12px 0 36px rgba(0,0,0,0.5); }
.agent-head { padding:14px 16px; border-bottom:1px solid var(--border); display:flex; justify-content:space-between; align-items:center; }
.agent-cfg { padding:10px 14px; border-bottom:1px solid var(--border); display:flex; flex-direction:column; gap:8px; background:#070b14; }
.agent-cfg input { background:var(--bg2); color:#fff; border:1px solid var(--border); border-radius:6px; padding:7px 10px; font-size:12px; }
.agent-chips { padding:10px 14px; display:flex; gap:6px; flex-wrap:wrap; border-bottom:1px solid var(--border); }
.chip { background:rgba(56,189,248,0.12); color:var(--accent); border:1px solid rgba(56,189,248,0.28); border-radius:999px; padding:4px 10px; font-size:11.5px; cursor:pointer; }
.chip:hover { background:rgba(56,189,248,0.24); }
.agent-msgs { flex:1; overflow-y:auto; padding:14px; display:flex; flex-direction:column; gap:10px; }
.agent-msg { display:flex; }
.agent-msg.user { justify-content:flex-end; }
.agent-bubble { max-width:88%; padding:10px 12px; border-radius:10px; font-size:13px; line-height:1.6; background:rgba(30,41,59,0.85); border:1px solid var(--border); }
.agent-msg.user .agent-bubble { background:rgba(2,132,199,0.28); border-color:rgba(56,189,248,0.4); }
.agent-tools { display:flex; gap:5px; flex-wrap:wrap; margin-top:6px; }
.agent-input { padding:12px 14px; border-top:1px solid var(--border); display:flex; gap:8px; }
.agent-input input { flex:1; background:#070b14; color:#fff; border:1px solid var(--border); border-radius:8px; padding:8px 10px; font-size:13px; }
</style>
