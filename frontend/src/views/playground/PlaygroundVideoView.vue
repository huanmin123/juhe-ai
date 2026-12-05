<template>
  <a-card class="page-card responsive-page-card video-workbench">
    <a-alert v-if="errorMessage && !composerOpen" class="video-page-error" type="error" show-icon closable :message="errorMessage" @close="errorMessage = ''" />
    <a-alert v-if="pendingRecovery && !submitting" class="video-recovery-alert" type="warning" show-icon :message="`发现 ${formatAge(pendingRecovery.createdAt)} 前未收到回执的生成提交`">
      <template #description>
        <span>恢复会使用原 requestId 查询或重放同一意图；不会为受理未知的尝试创建新编号。</span>
        <div class="video-submit-row video-recovery-actions">
          <a-button v-if="!simulateVideo" size="small" type="primary" :loading="submitting" @click="recoverPendingSubmission">恢复原提交</a-button>
          <a-button size="small" @click="discardPendingSubmission">清除本机恢复记录</a-button>
        </div>
      </template>
    </a-alert>
    <div class="video-workbench-layout">
      <aside class="video-set-sidebar">
        <div class="video-set-sidebar-head">
          <h3>视频集</h3>
          <div class="video-icon-actions">
            <a-button type="text" class="video-icon-button" :loading="setsLoading || keysLoading" @click="refreshWorkbench" aria-label="刷新视频集" title="刷新视频集"><template #icon><ReloadOutlined /></template></a-button>
            <a-button type="text" class="video-icon-button" @click="createSet" aria-label="新建视频集" title="新建视频集"><template #icon><PlusOutlined /></template></a-button>
          </div>
        </div>
        <a-empty v-if="!setsLoading && !sets.length" description="还没有视频集" />
        <a-spin v-else-if="setsLoading" />
        <div class="video-set-list">
          <button v-for="set in sets" :key="set.setId" type="button" class="video-set-item" :class="{ 'is-active': set.setId === activeSetId }" :aria-current="set.setId === activeSetId ? 'true' : undefined" @click="selectSet(set.setId)">
            <VideoCameraOutlined class="video-set-icon" aria-hidden="true" />
            <span><strong>{{ set.name }}</strong><small>{{ set.shotCount }} 个分镜</small></span>
          </button>
        </div>
      </aside>
      <section class="video-workbench-main">
        <section class="video-set-settings">
          <div class="video-set-settings-head"><div><h3>{{ activeSetName || '视频集' }}</h3><p v-if="detail?.brief">{{ detail.brief }}</p></div>
            <div v-if="detail" class="video-icon-actions"><template v-if="!detail.shots.length"><a-button v-if="hasStoryboardToReview" size="small" :disabled="!canSplitStoryboard" @click="openStoryboard"><template #icon><PartitionOutlined /></template>查看拆镜结果</a-button><a-popconfirm v-else title="根据剧本和素材拆分镜？" ok-text="开始拆镜" cancel-text="取消" @confirm="openStoryboard"><a-button size="small" :disabled="!canSplitStoryboard" :loading="storyboardSubmitting"><template #icon><PartitionOutlined /></template>根据剧本拆分镜</a-button></a-popconfirm></template><a-button v-if="detail.shots.length" size="small" :loading="exportLoading" @click="openExportPreview(true)"><template #icon><DownloadOutlined /></template>导出 ZIP</a-button><a-button size="small" @click="assetsOpen = true"><template #icon><FolderOpenOutlined /></template>集内素材</a-button><a-button type="text" class="video-icon-button" @click="openSetEditor" :aria-label="detail.apiKeyId ? '编辑视频集资料' : '补齐视频集资料'" :title="detail.apiKeyId ? '编辑视频集资料' : '补齐视频集资料'"><template #icon><EditOutlined /></template></a-button>
              <a-popconfirm title="删除视频集及其素材和全部历史？在途任务可能阻止删除。" ok-text="删除" cancel-text="取消" @confirm="deleteSet"><a-button type="text" class="video-icon-button" danger aria-label="删除视频集" title="删除视频集"><template #icon><DeleteOutlined /></template></a-button></a-popconfirm>
            </div>
          </div>
          <small v-if="detail && !detail.apiKeyId" class="video-warning">此旧视频集尚未绑定项目 Key。补齐资料后才能创建草稿、拆镜或生成。</small>
          <small v-else-if="detail?.apiKeyId && keyUnavailable(detail.apiKeyId)" class="video-warning">视频集的 API Key 已不可用，请在设置中更换。</small>
          <small v-else-if="detail && !hasFixedSetFormat" class="video-warning">请在视频集设置中补齐画幅和分辨率后拆镜。</small>
          <small v-else-if="detail?.script && !assets.length" class="video-workbench-hint">拆镜前请先添加集内素材。</small>
        </section>
        <div class="video-history">
        <div class="video-shot-heading">
          <div><h3>分镜</h3><span v-if="detail">{{ detail.shots.length }} 个分镜<span v-if="detail.shots.length"> · 预计 {{ detail.shots.reduce((sum, shot) => sum + (shotInput(shot)?.params.duration || 0), 0) }} 秒</span></span><span v-if="simulateVideo" class="video-demo-badge">模拟预览</span></div>
          <div v-if="activeSetId" class="video-icon-actions">
            <a-button type="text" class="video-icon-button" @click="openWorkbenchComposer" aria-label="手动新增分镜" title="手动新增分镜"><template #icon><PlusOutlined /></template></a-button>
          </div>
        </div>
        <a-empty v-if="!detail || !detail.shots.length" :description="detail ? '拆镜后，草稿会显示在这里' : '请选择或新建视频集'" />
        <div v-else class="video-shots">
          <article v-for="shot in detail.shots" :key="shot.shotId" class="video-shot">
            <div class="video-shot-top">
              <strong>镜头 {{ shot.sortIndex + 1 }} {{ displayedShotTitle(shot) }}</strong>
              <div class="video-submit-row">
                <template v-for="generation in visibleGenerations(shot)" :key="generation.generationId">
                  <a-button v-if="generation.status === 'completed' && canRetrieveVideo(generation)" type="text" class="video-icon-button" :loading="downloadLoadingId === generation.generationId" @click="downloadGeneration(generation)" aria-label="下载视频" title="下载视频"><template #icon><DownloadOutlined /></template></a-button>
                </template>
                <a-popconfirm v-if="canGenerateShot(shot)" :key="`generate:${selectedGeneration(shot)?.generationId || 'legacy'}`" title="确认生成此版本的视频？" :description="generationContinuityDescription(shot)" :ok-button-props="{ disabled: Boolean(generationContinuityBlocker(shot)) }" ok-text="生成" cancel-text="取消" @open-change="captureGenerateConfirmation(shot, $event)" @confirm="confirmStartShot(shot)"><a-button type="text" class="video-icon-button video-shot-generate" :disabled="!!pendingRecovery || submitting" aria-label="生成视频" title="生成视频"><template #icon><VideoCameraOutlined /></template></a-button></a-popconfirm>
                <a-popconfirm v-if="selectedGeneration(shot) && isActiveVersion(selectedGeneration(shot)!)" :key="`stop:${selectedGeneration(shot)!.generationId}`" title="确认停止此版本的生成？" ok-text="停止" cancel-text="取消" @confirm="stopVersion(selectedGeneration(shot)!)"><a-button type="text" class="video-icon-button" danger aria-label="停止生成" title="停止生成"><template #icon><CloseOutlined /></template></a-button></a-popconfirm>
                <a-button v-if="shot.draftInput || selectedGeneration(shot)" type="text" class="video-icon-button" aria-label="编辑分镜" title="编辑分镜" @click="editShotDraft(shot)"><template #icon><EditOutlined /></template></a-button>
                <a-button type="text" class="video-icon-button" aria-label="查看版本" title="查看版本" @click="openVersions(shot)"><template #icon><HistoryOutlined /></template></a-button>
                <a-popconfirm v-if="selectedGeneration(shot)?.status === 'submission_unknown'" :key="`abandon:${selectedGeneration(shot)!.generationId}`" :title="`放弃本地跟踪 V${selectedGeneration(shot)!.attemptNo}？`" description="上游可能已受理或计费，仅停止本地跟踪，不影响上游任务。" ok-text="确认放弃" cancel-text="取消" @confirm="abandonVersion(selectedGeneration(shot)!)"><a-button type="text" danger :aria-label="`放弃本地跟踪 V${selectedGeneration(shot)!.attemptNo}`" :title="`放弃本地跟踪 V${selectedGeneration(shot)!.attemptNo}`"><template #icon><DisconnectOutlined /></template>放弃本地跟踪</a-button></a-popconfirm>
                <a-popconfirm title="删除该分镜及其版本？存在活动依赖时无法删除。" ok-text="删除" cancel-text="取消" @confirm="deleteShot(shot.shotId)">
                  <a-button type="text" class="video-icon-button" danger aria-label="删除分镜" title="删除分镜"><template #icon><DeleteOutlined /></template></a-button>
                </a-popconfirm>
              </div>
            </div>
            <section class="video-shot-content">
              <button v-if="simulationByVersion[selectedGeneration(shot)?.generationId || ''] === 'completed'" type="button" class="video-result-preview video-demo-preview" aria-label="播放模拟视频" title="播放模拟视频" @click="openSimulationPreview"><PlayCircleOutlined aria-hidden="true" /></button>
              <template v-for="generation in visibleGenerations(shot)" :key="generation.generationId">
                <button v-if="canRetrieveVideo(generation)" type="button" class="video-result-preview" aria-label="播放分镜视频" :disabled="Boolean(previewLoadingId)" @click="playGeneration(generation)">
                  <img v-if="generation.lastFrameUrl && !unavailableCovers.has(generation.generationId)" :src="apiUrl(generation.lastFrameUrl)" alt="" loading="lazy" @error="unavailableCovers.add(generation.generationId)" />
                  <a-spin v-if="previewLoadingId === generation.generationId" size="small" />
                  <PlayCircleOutlined v-else aria-hidden="true" />
                </button>
              </template>
              <div v-if="!hasShotPreview(shot)" class="video-shot-placeholder" aria-hidden="true"><a-spin v-if="selectedGeneration(shot) && isActiveVersion(selectedGeneration(shot)!)" /><VideoCameraOutlined v-else /></div>
              <div class="video-shot-info">
                <div class="video-shot-status-row">
                  <strong>V{{ selectedGeneration(shot)?.attemptNo || 1 }}</strong>
                  <span class="video-draft-status" :class="`is-${shotDisplayStatus(shot)}`" aria-live="polite">{{ shotStatus(shot) }}</span>
                  <span v-if="showDraftSummary(shot)" class="video-shot-spec">{{ shotSpecs(shot) }}</span>
                </div>
                <p v-if="!showDraftSummary(shot) && shot.scriptExcerpt" class="video-shot-script video-completed-script">{{ shot.scriptExcerpt }}</p>
                <template v-if="showDraftSummary(shot)">
                <div class="video-shot-draft-summary">
                  <p v-if="shot.scriptExcerpt" class="video-shot-script"><strong>剧情</strong>{{ shot.scriptExcerpt }}</p>
                  <p v-if="!shot.scriptExcerpt" class="video-shot-prompt">{{ shotPromptText(shot) || '未填写画面描述' }}</p>
                </div>
                <a-alert v-if="shotInput(shot)?.missingAssets?.length" type="warning" show-icon :message="`待人工确认素材：${shotInput(shot)!.missingAssets!.join('、')}`" />
                </template>
                <template v-for="generation in visibleGenerations(shot).filter(version => version.status !== 'pending')" :key="generation.generationId">
                  <small v-if="generation.expired && !generation.archived" class="video-warning">视频内容已过期</small>
                  <small v-else-if="!generation.archived && keyUnavailable(generation.inputs.apiKeyId) && (generation.status === 'completed' || isPending(generation.status))" class="video-warning">
                    原 API Key 已不可用，{{ generation.status === 'completed' ? '无法取回视频' : '已停止自动查询' }}
                  </small>
                  <small v-else-if="generation.trackingState === 'unavailable'" class="video-warning">暂时无法跟踪</small>
                  <a-alert v-if="generation.message && generation.status !== 'completed'" type="warning" show-icon :message="generation.message" />
                  <div v-if="generation.status === 'completed'" class="video-generation-actions">
                    <a-button v-if="!generation.archived" size="small" @click="retryArchive(generation.generationId)">重试保存文件</a-button>
                    <a-upload v-if="generation.tailFramePending" accept="image/*" :show-upload-list="false" :before-upload="(file: File) => uploadTailFrame(generation, file)">
                      <a-button type="text" class="video-icon-button" :loading="tailFrameUploadingId === generation.generationId" aria-label="补传尾帧" title="补传尾帧"><template #icon><UploadOutlined /></template></a-button>
                    </a-upload>
                    <a-button v-if="generation.lastFrameUrl && !pendingRecovery && !detail?.generationSettings" type="text" class="video-icon-button" @click="useLastFrame(generation)" aria-label="用此尾帧创建下一镜" title="用此尾帧创建下一镜"><template #icon><StepForwardOutlined /></template></a-button>
                  </div>
                </template>
              </div>
            </section>
          </article>
        </div>
        </div>
      </section>
    </div>
    <a-drawer v-model:open="versionsOpen" title="分镜版本" placement="right" :width="400">
      <div v-for="version in versionDrawerShot?.generations || []" :key="version.generationId" class="video-export-row">
        <strong>V{{ version.attemptNo }} · {{ versionStatus(version) }}</strong>
        <span>{{ version.inputs.modelId }} · {{ version.inputs.params.duration }} 秒</span>
        <a-button size="small" :type="versionDrawerShot?.preferredGenerationId === version.generationId ? 'primary' : 'default'" @click="chooseVersion(version)">{{ versionDrawerShot?.preferredGenerationId === version.generationId ? '当前版本' : '选择此版本' }}</a-button>
        <a-button type="link" size="small" :loading="regenerateLoadingId === version.generationId" :disabled="Boolean(regenerateLoadingId) && regenerateLoadingId !== version.generationId" @click="startRegenerate(version)">再生成一版</a-button>
        <a-popconfirm v-if="version.status === 'submission_unknown'" :title="`放弃本地跟踪 V${version.attemptNo}？`" description="上游可能已受理或计费，仅停止本地跟踪，不影响上游任务。" ok-text="确认放弃" cancel-text="取消" @confirm="abandonVersion(version)">
          <a-button type="link" size="small" danger>放弃本地跟踪</a-button>
        </a-popconfirm>
        <a-popconfirm :title="`删除 V${version.attemptNo}？该版本的视频和尾帧也会删除。`" ok-text="删除" cancel-text="取消" @confirm="deleteVersion(version)">
          <a-button type="text" danger class="video-icon-button" :disabled="(versionDrawerShot?.generations.length || 0) <= 1 || isActiveVersion(version)" :aria-label="`删除 V${version.attemptNo}`" :title="(versionDrawerShot?.generations.length || 0) <= 1 ? '至少保留一个版本' : isActiveVersion(version) ? '生成中的版本不能删除' : `删除 V${version.attemptNo}`"><template #icon><DeleteOutlined /></template></a-button>
        </a-popconfirm>
      </div>
    </a-drawer>
    <a-modal v-model:open="regenerateOpen" :title="regenerateSnapshot ? `再生成一版 V${regenerateSnapshot.attemptNo}` : '再生成一版'" ok-text="回填并编辑" cancel-text="取消" :mask-closable="false" :keyboard="!regenerateApplying" :closable="!regenerateApplying" :cancel-button-props="{ disabled: regenerateApplying }" :confirm-loading="regenerateApplying" @ok="confirmRegenerate" @cancel="regenerateSnapshot = undefined">
      <template v-if="regenerateSnapshot">
        <a-descriptions size="small" :column="1" :bordered="false">
          <a-descriptions-item label="原版本">V{{ regenerateSnapshot.attemptNo }} · {{ versionStatus(regenerateSnapshot) }}</a-descriptions-item>
          <a-descriptions-item label="模型与参数">{{ regenerateModelParams }}</a-descriptions-item>
          <a-descriptions-item label="提示词"><div class="video-regenerate-prompt">{{ regeneratePromptText }}</div></a-descriptions-item>
          <a-descriptions-item label="输入素材">
            <div v-if="regenerateAssetSnapshots.length || regenerateFirstFrameLine" class="video-regenerate-assets">
              <span v-for="asset in regenerateAssetSnapshots" :key="asset.id">{{ asset.label }} · {{ snapshotCategoryLabel(asset.category) }}</span>
              <span v-if="regenerateFirstFrameLine">{{ regenerateFirstFrameLine }}</span>
            </div>
            <span v-else>无额外输入素材</span>
          </a-descriptions-item>
        </a-descriptions>
        <a-alert v-if="regenerateSnapshot.inputs.missingAssets?.length" class="video-regenerate-alert" type="warning" show-icon :message="`缺失素材：${regenerateSnapshot.inputs.missingAssets.join('、')}。回填后需在编辑器中重新绑定或移除。`" />
        <a-alert class="video-regenerate-alert" type="warning" show-icon message="回填将替换当前编辑内容。" description="再次生成会发起新的模型调用并可能产生费用。" />
        <a-alert v-if="regenerateSnapshot.status === 'submission_unknown'" class="video-regenerate-alert" type="error" show-icon message="原请求受理情况未知，可能重复计费。" />
      </template>
    </a-modal>
    <a-modal v-model:open="composerOpen" :title="targetShotId ? '编辑分镜' : '新增分镜'" :footer="null" width="760px"
      :mask-closable="false" :closable="!submitting && !draftSaving" :keyboard="!submitting && !draftSaving">
        <a-form class="video-composer" layout="vertical" @submit.prevent="saveShotDraft">
          <a-alert v-if="errorMessage" type="error" show-icon :message="errorMessage" />
          <a-form-item label="分镜标题" required><a-input v-model:value="composerShotTitle" :maxlength="120" placeholder="例如 拿出旧表" /></a-form-item>
          <div class="video-model-row">
          <a-form-item label="视频模型" required :help="apiKeyId && !modelsLoading && !modelOptions.length ? (modelLoadError || '此 Key 没有可用视频模型，请选择其他 Key') : undefined">
            <a-select v-model:value="modelId" :options="modelOptions" :loading="modelsLoading" :disabled="!apiKeyId || modelsLoading || !modelOptions.length" show-search option-filter-prop="label" :placeholder="apiKeyId ? (modelsLoading ? '加载型号…' : '请选择视频模型') : '先选择 API Key'" @change="applyModelDefaults" />
            <a-button v-if="modelLoadError" type="link" size="small" @click="changeKey(apiKeyId)">重试加载</a-button>
          </a-form-item>
          </div>
          <a-form-item label="画面描述" required>
            <StoryboardPromptEditor ref="promptEditor" :model-value="promptParts" :assets="assets" :max-reference-images="selectedModel?.maxReferenceImages" :max-reference-audios="selectedModel?.maxReferenceAudios" :max-reference-videos="selectedModel?.maxReferenceVideos" @update:model-value="promptParts = $event" />
            <div class="video-prompt-meta">
              <span>{{ promptTextValue.length }}/4000 字</span>
              <span v-if="missingAssetIds.length" class="video-warning">有 {{ missingAssetIds.length }} 个素材已不可用</span>
            </div>
          </a-form-item>
          <a-form-item v-if="draftMissingAssets.length" label="待人工确认素材"><div v-for="(item, index) in draftMissingAssets" :key="index" class="video-submit-row"><a-input v-model:value="draftMissingAssets[index]" /><a-button type="text" danger :aria-label="`移除素材需求 ${item}`" @click="draftMissingAssets.splice(index, 1)"><template #icon><CloseOutlined /></template></a-button></div></a-form-item>
          <div v-if="selectedModel" class="video-params" aria-label="模型参数">
            <a-form-item label="时长"><a-input-number v-model:value="params.duration" :min="selectedModel.minDuration || selectedModel.params.duration" :max="selectedModel.maxDuration || selectedModel.params.duration" :precision="0" /> 秒</a-form-item>
            <a-form-item label="画幅"><span>{{ aspectRatioLabel(currentShotAspectRatio) }}</span></a-form-item>
            <a-form-item label="分辨率"><span>{{ detail?.generationSettings?.resolution || params.resolution }}</span></a-form-item>
          </div>
          <div class="video-extra-options">
            <a-checkbox v-if="showIndependentOpeningEditor" v-model:checked="independentOpening">独立开场</a-checkbox>
            <a-form-item v-if="selectedModel?.supportsFirstFrame" label="首帧">
              <a-select :value="firstFrameSelection" allow-clear placeholder="不指定首帧" :options="firstFrameOptions" @change="selectFirstFrame" />
            </a-form-item>
            <a-form-item v-if="selectedModel?.supportsAudioOutput" label="视频声音"><a-select v-model:value="audioStrategy" :options="audioStrategyOptions" /></a-form-item>
          </div>
          <a-alert v-if="editorContinuityNotice" type="warning" show-icon :message="editorContinuityNotice" />
          <div v-if="inputConflict" class="video-input-conflict" role="alert"><span>{{ inputConflict }}</span><a-button v-if="firstFrameSource" type="link" size="small" @click="clearFirstFrame">清除首帧</a-button><a-button v-if="audioOutput !== undefined && !selectedModel?.supportsAudioOutput" type="link" size="small" @click="audioOutput = undefined">清除声音设置</a-button><a-button v-if="missingAssetIds.length" type="link" size="small" @click="clearMissingReferences">移除失效素材</a-button></div>
          <a-alert v-if="modelId && !selectedModel && !modelsLoading" type="error" show-icon message="草稿中的型号当前不可用，请重新选择型号后生成；草稿内容仍可保存。" />
          <div class="video-submit-row">
            <a-button type="primary" html-type="submit" :loading="draftSaving" :disabled="!cleanShotTitle(composerShotTitle) || !promptTextValue.trim() || promptTextValue.length > 4000 || submitting"><template #icon><SaveOutlined /></template>{{ targetShotId ? '保存新版本' : '保存分镜' }}</a-button>
          </div>
        </a-form>
    </a-modal>
    <a-modal v-model:open="assetsOpen" title="集内素材" :footer="null" width="620px">
        <section class="video-assets-panel" aria-label="集内素材">
          <div class="video-assets-head">
            <div class="video-assets-actions">
              <a-button size="small" @click="openAssetEditor()"><template #icon><UploadOutlined /></template>添加素材</a-button>
            </div>
          </div>
          <a-spin v-if="assetsLoading" />
          <a-empty v-else-if="!assets.length" description="还没有素材" />
          <div v-else class="video-assets-list">
            <div v-for="asset in assets" :key="asset.id" class="video-asset-row" :class="{ 'is-video': asset.category === 'video' }">
              <video v-if="asset.category === 'video'" class="video-asset-video" :src="assetContentUrl(asset)" controls preload="metadata" :aria-label="`预览 ${asset.label}`" />
              <img v-else-if="asset.category !== 'audio'" :src="assetContentUrl(asset)" :alt="asset.label" />
              <span v-else class="video-audio-icon"><SoundOutlined aria-hidden="true" /></span>
              <div class="video-asset-info"><strong :title="asset.label">{{ asset.label }}</strong><small v-if="asset.description">{{ asset.description }}</small><small v-if="asset.category === 'video'">公网 URL 参考视频</small><small v-else>{{ formatBytes(asset.byteSize) }}{{ asset.durationMs ? ` · ${(asset.durationMs / 1000).toFixed(1)} 秒` : '' }}</small></div>
              <audio v-if="asset.category === 'audio'" :src="assetContentUrl(asset)" controls preload="metadata" :aria-label="`试听 ${asset.label}`" />
              <div class="video-asset-controls"><a-button type="text" class="video-icon-button" aria-label="编辑素材名称和描述" title="编辑素材名称和描述" @click="openAssetEditor(asset)"><template #icon><EditOutlined /></template></a-button>
              <a-popconfirm title="删除此素材？" ok-text="删除" cancel-text="取消" @confirm="removeAsset(asset)">
                <a-button type="text" class="video-icon-button" danger aria-label="删除素材" title="删除素材"><template #icon><DeleteOutlined /></template></a-button>
              </a-popconfirm>
              </div>
            </div>
          </div>
          <a-alert v-if="uploadError" type="warning" show-icon :message="uploadError" />
        </section>
    </a-modal>
    <a-modal v-model:open="setEditorOpen" wrap-class-name="video-set-editor-modal" :width="960" :destroy-on-close="true" :title="setEditorMode === 'create' ? '新建视频集' : (detail?.apiKeyId ? '编辑视频集' : '补齐视频集资料')" :confirm-loading="setSaving" :ok-button-props="{ disabled: !canSaveSet }" :ok-text="setEditorMode === 'create' ? '创建视频集' : '保存'" cancel-text="取消" :mask-closable="false" @ok="saveSet">
      <a-alert v-if="errorMessage" class="video-set-editor-error" type="error" show-icon :message="errorMessage" />
      <a-alert v-if="setEditorMode === 'edit' && detail?.shots.length" type="info" show-icon message="修改剧本或简介不会改变已有分镜和版本；已有分镜可能来自较早的资料。" />
      <a-form layout="vertical" class="video-set-editor-form">
        <section class="video-set-editor-story" aria-label="视频集内容">
        <div class="video-set-editor-section-head"><h3>视频集内容</h3><p>填写故事、事件和对白，供 AI 拆分镜头。</p></div>
        <a-form-item label="标题" html-for="video-set-title" required><a-input id="video-set-title" v-model:value="setEditor.name" :maxlength="100" placeholder="为本集命名" /></a-form-item>
        <a-form-item label="简介" html-for="video-set-brief" required><a-textarea id="video-set-brief" v-model:value="setEditor.brief" :maxlength="200" :rows="2" placeholder="说明这集视频的主题或用途" /></a-form-item>
        <a-form-item label="剧本" html-for="video-set-script" required class="video-set-editor-script"><a-textarea id="video-set-script" v-model:value="setEditor.script" :maxlength="20000" :rows="12" placeholder="输入故事正文、广告故事或解说提纲" /></a-form-item>
        </section>
        <section class="video-set-editor-settings" aria-label="生成设置">
        <div class="video-set-editor-section-head"><h3>生成设置</h3><p>画幅和分辨率作为整集统一规格。</p></div>
        <a-form-item label="项目 API Key" html-for="video-set-key" required :help="!keyOptions.length ? '当前没有可用的 API Key' : undefined"><a-select id="video-set-key" v-model:value="setEditor.apiKeyId" :options="keyOptions" :loading="keysLoading" show-search option-filter-prop="label" placeholder="选择同时用于本集文本和视频调用的 Key" @change="loadEditorModels(true)" /></a-form-item>
        <a-form-item label="拆镜文本模型" html-for="video-set-text-model" required :help="!storyboardModelsLoading && !storyboardTextModelOptions.length ? '此 Key 没有可用文本模型' : undefined"><a-select id="video-set-text-model" v-model:value="storyboardTextModelId" :options="storyboardTextModelOptions" :loading="storyboardModelsLoading" /></a-form-item>
        <a-form-item label="视频模型" html-for="video-set-video-model" required :help="!editorModelsLoading && !editorModels.length ? '此 Key 没有可用视频模型' : undefined"><a-select id="video-set-video-model" v-model:value="storyboardVideoModelId" :options="editorModels.map(model => ({ value: model.modelId, label: model.modelId + ' · ' + model.providerCode }))" :loading="editorModelsLoading" @change="selectStoryboardVideoModel" /></a-form-item>
        <div class="video-set-editor-specs">
          <a-form-item label="画幅" html-for="video-set-ratio" required><a-select id="video-set-ratio" :value="storyboardVideoParams.aspectRatio || undefined" :options="storyboardVideoModel ? aspectRatioOptions(storyboardVideoModel).filter(option => option.value !== 'adaptive') : []" :disabled="!storyboardVideoModel" :placeholder="storyboardVideoModel ? '请选择画幅' : '请先选择视频模型'" @change="storyboardVideoParams.aspectRatio = $event" /></a-form-item>
          <a-form-item label="分辨率" html-for="video-set-resolution" required><a-select id="video-set-resolution" :value="storyboardVideoParams.resolution || undefined" :options="storyboardVideoModel ? resolutionOptions(storyboardVideoModel) : []" :disabled="!storyboardVideoModel" :placeholder="storyboardVideoModel ? '请选择分辨率' : '请先选择视频模型'" @change="storyboardVideoParams.resolution = $event" /></a-form-item>
        </div>
        <template v-if="storyboardVideoModel">
          <a-form-item label="单镜时长范围" required extra="AI 根据剧情在此范围内安排每镜时长。"><div class="video-duration-range"><a-input-number v-model:value="storyboardDurationMin" aria-label="单镜最短时长（秒）" :min="storyboardVideoModel.minDuration || storyboardVideoModel.params.duration" :max="storyboardDurationMax" :precision="0" /><span>秒</span><span>至</span><a-input-number v-model:value="storyboardDurationMax" aria-label="单镜最长时长（秒）" :min="storyboardDurationMin" :max="storyboardVideoModel.maxDuration || storyboardVideoModel.params.duration" :precision="0" /><span>秒</span></div></a-form-item>
          <a-form-item v-if="storyboardVideoModel.supportsAudioOutput" label="视频声音" html-for="video-set-audio" :extra="storyboardAudioStrategy === 'default' ? '是否生成音轨由模型默认设置决定。' : storyboardAudioStrategy === 'on' ? '生成视频时同时生成声音。' : '生成的视频不带声音。'"><a-select id="video-set-audio" v-model:value="storyboardAudioStrategy" :options="audioStrategyOptions" /></a-form-item>
        </template>
        </section>
      </a-form>
    </a-modal>
    <a-modal v-model:open="assetEditorOpen" :title="assetEditor.assetId ? '编辑素材信息' : '添加集内素材'" :confirm-loading="uploadLoading" :ok-button-props="{ disabled: !canSaveAsset }" ok-text="保存素材" cancel-text="取消" @ok="saveAsset">
      <a-alert v-if="uploadError" class="video-asset-editor-error" type="error" show-icon :message="uploadError" />
      <a-alert v-if="assetEditor.assetId && detail?.shots.length" type="info" show-icon message="已有分镜可能来自修改前的素材描述，历史版本保持原快照。" />
      <a-form layout="vertical">
        <a-form-item v-if="!assetEditor.assetId" label="素材类型" required>
          <a-radio-group v-model:value="assetEditor.category" @change="onAssetCategoryChange">
            <a-radio-button value="image">图片</a-radio-button>
            <a-radio-button value="audio">音频</a-radio-button>
            <a-radio-button value="video">参考视频</a-radio-button>
          </a-radio-group>
        </a-form-item>
        <a-form-item v-else label="素材类型"><span>{{ assetCategoryLabel(assetEditor.category) }}</span></a-form-item>
        <a-form-item v-if="!assetEditor.assetId && assetEditor.category === 'video'" label="公网 URL" required extra="参考视频只保存公网 http(s) 地址，不下载或转存文件；请确认上游可访问该链接。">
          <a-input v-model:value="assetEditor.videoUrl" placeholder="https://example.com/action.mp4" :maxlength="2048" />
        </a-form-item>
        <a-form-item v-else-if="!assetEditor.assetId" label="素材文件" required>
          <div class="video-asset-file-field">
            <span class="video-asset-file-icon" aria-hidden="true"><UploadOutlined /></span>
            <div class="video-asset-file-meta">
              <strong :title="assetEditor.file?.name">{{ assetEditor.file?.name || '尚未选择文件' }}</strong>
              <small v-if="assetEditor.file">{{ formatBytes(assetEditor.file.size) }} · 可重新选择文件</small>
              <small v-else>{{ assetEditor.category === 'audio' ? '支持 WAV / MP3 音频（≤8 MiB）' : '支持 PNG / JPEG / WebP 图片（≤10 MiB）' }}</small>
            </div>
            <a-upload class="video-asset-file-action" :accept="assetEditor.category === 'audio' ? 'audio/wav,audio/x-wav,audio/mpeg,audio/mp3' : 'image/png,image/jpeg,image/webp'" :show-upload-list="false" :disabled="uploadLoading" :before-upload="handleAssetFile">
              <a-button size="small" :disabled="uploadLoading">{{ assetEditor.file ? '重新选择' : '选择文件' }}</a-button>
            </a-upload>
          </div>
        </a-form-item>
        <a-form-item label="名称" required><a-input v-model:value="assetEditor.label" :maxlength="120" placeholder="便于在分镜中识别的名称" /></a-form-item>
        <a-form-item label="描述" required><a-textarea v-model:value="assetEditor.description" :maxlength="1000" :rows="3" placeholder="说明人物、场景、用途或内容" /></a-form-item>
      </a-form>
    </a-modal>
    <a-modal v-model:open="storyboardOpen" title="剧本拆镜审核" width="760px" :footer="null" :mask-closable="!storyboardSubmitting">
      <div class="video-storyboard-panel">
        <a-alert v-if="storyboardError" type="error" show-icon :message="storyboardError" />
          <a-alert v-if="detail?.shots.length" type="warning" show-icon message="视频集已有分镜，不能重新拆镜或加入候选。请先删除全部分镜；删除分镜会同时删除其版本和成片。" />
        <template v-if="!storyboard || storyboard.status === 'failed'">
          <a-alert v-if="storyboard?.message" type="error" show-icon :message="storyboard.message" />
          <a-spin v-if="storyboardSubmitting" tip="正在拆分镜头…" />
          <div v-else class="video-submit-row"><a-button type="primary" :disabled="!canStartStoryboard" @click="startStoryboard">重新拆镜</a-button><a-button v-if="storyboard?.status === 'failed' && storyboardPending()[activeSetId || '']?.requestId" :loading="storyboardSubmitting" @click="refreshStoryboard">查询原请求</a-button></div>
        </template>
        <template v-else>
          <p v-if="storyboardBatchSummary" class="video-batch-summary">{{ storyboardBatchSummary }}</p>
          <p v-if="storyboardShots.length" class="video-batch-summary">共 {{ storyboardShots.length }} 镜 · 预计 {{ storyboardShots.reduce((sum, shot) => sum + (shot.input.params.duration || 0), 0) }} 秒</p>
          <a-alert v-if="storyboard.status === 'running'" type="info" show-icon message="拆镜请求正在处理或回执尚未确认"><template #description><div class="video-submit-row"><a-button size="small" :loading="storyboardSubmitting" @click="refreshStoryboard">查询原请求</a-button><a-button v-if="!simulateVideo" size="small" :loading="storyboardSubmitting" :disabled="!storyboardPending()[activeSetId || '']?.requestId" @click="retryStoryboard">重放同一请求</a-button></div></template></a-alert>
          <a-alert v-if="storyboard.message" type="info" show-icon :message="storyboard.message" />
          <div v-if="storyboardShots.length" class="video-storyboard-list">
            <article v-for="(shot, index) in storyboardShots" :key="index" class="video-storyboard-shot">
              <div class="video-shot-top">
                <strong>镜头 {{ index + 1 }} {{ cleanShotTitle(shot.title) }} · {{ shot.input.params.duration }} 秒</strong>
                <a-button type="text" class="video-icon-button" danger aria-label="移除候选分镜" title="移除候选分镜" @click="storyboardShots.splice(index, 1)"><template #icon><DeleteOutlined /></template></a-button>
              </div>
              <a-form layout="vertical">
                <a-form-item label="标题" required><a-input v-model:value="shot.title" :maxlength="120" /></a-form-item>
                <a-form-item label="剧本片段"><a-textarea v-model:value="shot.scriptExcerpt" :rows="2" /></a-form-item>
                <a-form-item label="画面描述"><StoryboardPromptEditor :model-value="shot.input.promptParts" :assets="assets" :max-reference-images="storyboardShotModel(shot)?.maxReferenceImages" :max-reference-audios="storyboardShotModel(shot)?.maxReferenceAudios" :max-reference-videos="storyboardShotModel(shot)?.maxReferenceVideos" @update:model-value="setStoryboardParts(shot, $event)" /></a-form-item>
                <a-checkbox v-if="showStoryboardIndependentOpening(shot, index)" :checked="Boolean(shot.input.inputs?.independentOpening)" @update:checked="setStoryboardIndependentOpening(shot, $event)">独立开场</a-checkbox>
                <p v-if="storyboardMediaIssue(shot)" class="video-warning">{{ storyboardMediaIssue(shot) }}</p>
              </a-form>
              <a-alert v-if="shot.missingAssets?.length" type="warning" show-icon :message="`待人工确认素材：${shot.missingAssets.join('、')}`"><template #description>请修正素材引用或参数。<a-button size="small" @click="shot.missingAssets = []">已处理，清除提示</a-button></template></a-alert>
            </article>
          </div>
        </template>
      </div>
      <div v-if="storyboard && storyboard.status !== 'failed'" class="video-submit-row video-storyboard-actions">
        <a-button v-if="storyboard.requestId !== simulatedStoryboardID" :disabled="storyboard.status !== 'ready' || !canAcceptStoryboard || storyboardSubmitting" :loading="storyboardAccepting" type="primary" @click="acceptStoryboard">整批加入视频集（{{ storyboardShots.length }}）</a-button>
        <a-popconfirm v-if="storyboard.status === 'ready'" title="重新拆镜将放弃当前本机审核候选及修改，是否继续？" ok-text="放弃并重新拆镜" cancel-text="取消" @confirm="restartStoryboard"><a-button :disabled="storyboardAccepting || storyboardSubmitting || !canStartStoryboard">重新拆镜</a-button></a-popconfirm>
        <a-button @click="closeStoryboard">关闭</a-button>
      </div>
    </a-modal>
    <a-modal v-model:open="exportOpen" title="导出整集 ZIP" :footer="null" width="660px">
      <a-alert v-if="exportError" type="error" show-icon :message="exportError" />
      <a-spin v-if="exportLoading" />
      <template v-else-if="exportPreview">
        <div v-if="exportIssues.length" class="video-export-list">
          <div v-for="shot in exportIssues" :key="shot.shotId" class="video-export-row">
            <strong>镜头 {{ shot.sortIndex + 1 }}<template v-if="shot.attemptNo"> · V{{ shot.attemptNo }}</template></strong>
            <span v-if="!shot.ready">{{ shot.issues?.includes('生成尚未完成') ? '生成尚未完成' : (shot.issues?.join('；') || '尚未就绪') }}</span>
            <span v-if="shot.warnings?.length" class="video-warning">{{ shot.warnings.join('；') }}</span>
            <a-button v-if="shot.generationId && shot.issues?.includes('视频尚未归档') && !shot.issues.includes('生成尚未完成')" type="link" size="small" @click="retryArchive(shot.generationId)">重试保存视频</a-button>
          </div>
        </div>
        <div class="video-submit-row"><a-button v-if="exportPreview.ready" type="primary" @click="downloadSetExport"><template #icon><DownloadOutlined /></template>下载 ZIP</a-button><a-button v-else @click="openExportPreview()">重新检查</a-button></div>
      </template>
      <a-button v-else-if="exportError" @click="openExportPreview()">重试</a-button>
    </a-modal>
    <a-modal v-model:open="previewOpen" title="分镜视频" :footer="null" width="760px" @after-close="clearPreview">
      <video v-if="previewUrl" class="video-preview" :src="previewUrl" controls @error="message.error('浏览器无法播放此视频文件')" />
      <a-button v-if="previewGeneration" block type="primary" @click="downloadGeneration(previewGeneration)">下载视频</a-button>
    </a-modal>
    <a-modal v-if="simulateVideo" v-model:open="simulationPreviewOpen" title="模拟样片" :footer="null" width="680px" destroy-on-close>
      <video v-if="simulationPreviewOpen" class="video-preview" :src="simulationPreviewURL" controls playsinline />
    </a-modal>
  </a-card>
</template>

<script setup lang="ts">
defineOptions({ name: 'PlaygroundVideoView' })

import { computed, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, watch } from 'vue'
import { CloseOutlined, DeleteOutlined, DisconnectOutlined, DownloadOutlined, EditOutlined, FolderOpenOutlined, HistoryOutlined, PartitionOutlined, PlayCircleOutlined, PlusOutlined, ReloadOutlined, SaveOutlined, SoundOutlined, StepForwardOutlined, UploadOutlined, VideoCameraOutlined } from '@ant-design/icons-vue'
import { message } from '@/lib/antd'
import { api } from '@/api/client'
import { PlaygroundStreamHttpError } from '@/api/domains/playground'
import { apiUrl } from '@/api/http'
import { extractApiErrorMessage } from '@/shared/apiError'
import { authState } from '@/composables/useAuth'
import type { ApiKeySummary } from '@/types/domain'
import type { PlaygroundStoryboard, PlaygroundStoryboardShot, PlaygroundVideoAsset, PlaygroundVideoGeneration, PlaygroundVideoGenerationInput, PlaygroundVideoGenerationReceipt, PlaygroundVideoGenerationStatus, PlaygroundVideoModelOption, PlaygroundVideoParams, PlaygroundVideoPromptPart, PlaygroundVideoSetDetail, PlaygroundVideoSetSummary, PlaygroundVideoShot, PlaygroundVideoStartRequest, PlaygroundVideoMediaInputs, PlaygroundVideoExportPreview } from '@/types/domain/playground'
import { apiKeyOptionLabel } from './usePlaygroundCatalog'
import StoryboardPromptEditor from './StoryboardPromptEditor.vue'
import { videoSubmissionSnapshot } from './videoSubmissionSnapshot'

type VideoGenerationPayload = Omit<PlaygroundVideoStartRequest, 'setId'>
interface PendingVideoSubmission {
  viewerId: string
  createdAt: number
  setId?: string
  targetShotId?: string
  payload: VideoGenerationPayload
}
interface VideoDraft {
  title: string
  promptParts: PlaygroundVideoPromptPart[]
  modelId?: string
  params: PlaygroundVideoParams
  audioOutput?: boolean
  /** 旧草稿把参考图/音频存在独立列表；读取时并入提示词。 */
  referenceIds?: string[]
  referenceAudioIds?: string[]
  firstFrame?: PlaygroundVideoMediaInputs['firstFrame']
  independentOpening?: boolean
  targetShotId?: string
  replayFromGenerationId?: string
  missingAssets: string[]
}

const keys = ref<ApiKeySummary[]>([])
const keysLoaded = ref(false)
const rejectedKeys = reactive(new Set<string>())
const keyModels = ref<PlaygroundVideoModelOption[]>([])
const sets = ref<PlaygroundVideoSetSummary[]>([])
const detail = ref<PlaygroundVideoSetDetail>()
const assets = ref<PlaygroundVideoAsset[]>([])
const apiKeyId = ref<string>()
const modelId = ref<string>()
const activeSetId = ref<string>()
const promptParts = ref<PlaygroundVideoPromptPart[]>([{ type: 'text', text: '' }])
const promptEditor = ref<InstanceType<typeof StoryboardPromptEditor>>()
const targetShotId = ref<string>()
const composerShotTitle = ref('')
const replayFromGenerationId = ref<string>()
const submitting = ref(false)
const draftSaving = ref(false)
const setsLoading = ref(false)
const keysLoading = ref(false)
const modelsLoading = ref(false)
const assetsLoading = ref(false)
const uploadLoading = ref(false)
const errorMessage = ref('')
const uploadError = ref('')
const pendingRecovery = ref<PendingVideoSubmission>()
const composerOpen = ref(false)
const assetsOpen = ref(false)
const modelLoadError = ref('')
const unavailableCovers = reactive(new Set<string>())
const previewLoadingId = ref<string>()
const downloadLoadingId = ref<string>()
const tailFrameUploadingId = ref<string>()
type SimulationStatus = 'queued' | 'running' | 'completed' | 'stopped'
const simulateVideo = import.meta.env.DEV && ['localhost', '127.0.0.1'].includes(window.location.hostname)
const simulatedStoryboardID = ref<string>()
const simulationPreviewOpen = ref(false)
const simulationPreviewURL = simulateVideo ? new URL('./sample-video.mp4', import.meta.url).href : undefined
const simulationByVersion = reactive<Record<string, SimulationStatus>>({})
const generateConfirmations = new Map<string, { versionId: string; previousGenerationId?: string }>()
const versionsOpen = ref(false)
const versionDrawerShotId = ref<string>()
const versionDrawerShot = computed(() => detail.value?.shots.find(shot => shot.shotId === versionDrawerShotId.value))
const regenerateLoadingId = ref<string>()
const regenerateOpen = ref(false)
const regenerateApplying = ref(false)
const regenerateSnapshot = ref<PlaygroundVideoGeneration>()
const regenerateAssetSnapshots = computed(() => {
  const input = regenerateSnapshot.value?.inputs
  const listed = input?.assetSnapshots
  if (listed?.length || !input) return listed || []
  // pending 版本未冻结 assetSnapshots（CreateVersion 仅存草稿输入），按引用 ID 从当前素材库派生展示
  const resolve = (ids: string[] | undefined, category: string) => (ids || []).map(id => {
    const asset = assets.value.find(item => item.id === id)
    return { id, label: asset?.label || id, category: asset?.category || category, checksum: '', role: category }
  })
  return [...resolve(input.inputs?.referenceAssetIds, 'image'), ...resolve(input.inputs?.referenceAudioAssetIds, 'audio'), ...resolve(input.inputs?.referenceVideoAssetIds, 'video')]
})
const regeneratePromptText = computed(() => compilePromptText(regenerateSnapshot.value?.inputs.promptParts || []))
const regenerateModelParams = computed(() => {
  const input = regenerateSnapshot.value?.inputs
  if (!input) return ''
  const { duration, aspectRatio, resolution } = input.params
  return [input.modelId, duration ? `${duration} 秒` : '', aspectRatioLabel(aspectRatio), resolution].filter(Boolean).join(' · ')
})
const regenerateFirstFrameLine = computed(() => {
  const firstFrame = regenerateSnapshot.value?.inputs.inputs?.firstFrame
  if (!firstFrame) return ''
  if (firstFrame.source === 'asset') {
    const label = regenerateAssetSnapshots.value.find(asset => asset.id === firstFrame.assetId)?.label || assets.value.find(asset => asset.id === firstFrame.assetId)?.label
    return label ? `首帧：${label}` : '首帧：素材'
  }
  const sourceShot = detail.value?.shots.find(shot => shot.generations.some(generation => generation.generationId === firstFrame.sourceGenerationId))
  const sourceGeneration = sourceShot?.generations.find(generation => generation.generationId === firstFrame.sourceGenerationId)
  if (!sourceShot || !sourceGeneration) return '首帧：尾帧'
  return `首帧：镜头 ${sourceShot.sortIndex + 1} · V${sourceGeneration.attemptNo} 尾帧`
})
const simulationTimers = new Map<string, number[]>()
const previewOpen = ref(false)
const previewUrl = ref('')
const previewGeneration = ref<PlaygroundVideoGeneration>()
const activePollers = new Map<string, number>()
const stoppedPollEpoch = new Map<string, number>()
let versionSaveIntent: { shotId: string; snapshot: string; requestId: string } | undefined
const pollFailures = new Map<string, number>()
const params = reactive<PlaygroundVideoParams>({ duration: 0, aspectRatio: '', resolution: '' })
const audioOutput = ref<boolean | undefined>()
const firstFrameSource = ref<PlaygroundVideoMediaInputs['firstFrame']>()
const independentOpening = ref(false)
const firstFrameSelection = ref<string>()
const draftMissingAssets = ref<string[]>([])
const setEditorOpen = ref(false)
const setEditorMode = ref<'create' | 'edit'>('edit')
const assetEditorOpen = ref(false)
const assetEditor = reactive<{ assetId?: string; category: 'image' | 'audio' | 'video'; file?: File; videoUrl: string; label: string; description: string }>({ category: 'image', videoUrl: '', label: '', description: '' })
const storyboardOpen = ref(false)
const storyboardSubmitting = ref(false)
const storyboardAccepting = ref(false)
const storyboardModelsLoading = ref(false)
const storyboardError = ref('')
const storyboard = ref<PlaygroundStoryboard>()
const storyboardShots = ref<PlaygroundStoryboardShot[]>([])
const storyboardTextModelId = ref<string>()
const storyboardVideoModelId = ref<string>()
const storyboardVideoParams = reactive<PlaygroundVideoParams>({ duration: 0, aspectRatio: '', resolution: '' })
const storyboardDurationMin = ref(4)
const storyboardDurationMax = ref(15)
const exportOpen = ref(false)
const exportLoading = ref(false)
const exportError = ref('')
const exportPreview = ref<PlaygroundVideoExportPreview>()
const exportIssues = computed(() => exportPreview.value?.shots.filter((shot) => !shot.ready || shot.warnings?.length) || [])
const storyboardPendingStorageKey = computed(() => `video-storyboard-pending:${authState.currentUser.value?.id || ''}`)
function storyboardReviewStorageKey(setId: string, requestId: string): string {
  return `${storyboardPendingStorageKey.value}:review:${setId}:${requestId}`
}
watch(storyboardShots, (shots) => {
  const setId = activeSetId.value
  const request = storyboard.value
  if (!setId || request?.status !== 'ready') return
  try {
    sessionStorage.setItem(storyboardReviewStorageKey(setId, request.requestId), JSON.stringify(shots))
  } catch { /* 审核仍可继续，刷新后可取回服务端原候选。 */ }
}, { deep: true })
interface StoryboardPendingIntent { requestId: string; textModelId?: string; videoModelId?: string; videoParams?: PlaygroundVideoParams; durationMin?: number; durationMax?: number; targetTotalDuration?: number }
let storyboardPollTimer: number | undefined
const setSaving = ref(false)
const setEditor = reactive({ name: '', brief: '', script: '', apiKeyId: '' })
const draftsBySet = new Map<string, VideoDraft>()
let catalogRequest = 0

const keyOptions = computed(() => keys.value
  .filter((key) => !keyUnavailable(key.id))
  .map((key) => ({ value: key.id, label: apiKeyOptionLabel(key) })))
const modelOptions = computed(() => [...keyModels.value]
  .sort((a, b) => Number(/seedance/i.test(b.modelId)) - Number(/seedance/i.test(a.modelId)))
  .map((model) => ({ value: model.modelId, label: model.modelId + ' · ' + model.providerCode })))
const selectedModel = computed(() => keyModels.value.find((model) => model.modelId === modelId.value))
const editorContinuityNotice = computed(() => {
  const index = targetShotId.value ? (detail.value?.shots.findIndex(shot => shot.shotId === targetShotId.value) ?? -1) : -1
  // 显式首帧已覆盖自动续接，此时不再重复提示来源。
  if (index <= 0 || !detail.value?.generationSettings || !selectedModel.value?.supportsFirstFrame || firstFrameSource.value) return ''
  if (hasReferenceMedia.value) return '当前版本引用了参考素材，现有生成流程不会自动使用上一镜尾帧；请勿将其视为已续接。'
  if (independentOpening.value) return '当前版本设置为独立开场，不会自动使用上一镜尾帧。'
  const previous = detail.value.shots[index - 1]
  const version = previous && selectedGeneration(previous)
  return version?.lastFrameUrl ? `生成时将使用镜头 ${index} · V${version.attemptNo} 的尾帧作为首帧。` : `镜头 ${index} 的尾帧尚不可用，生成前需要补齐。`
})
const showIndependentOpeningEditor = computed(() => {
  const index = targetShotId.value ? (detail.value?.shots.findIndex(shot => shot.shotId === targetShotId.value) ?? -1) : (detail.value?.shots.length ?? 0)
  return index > 0 && Boolean(selectedModel.value?.supportsFirstFrame) && modelId.value !== 'doubao-seedance-2-5-260628' && !firstFrameSource.value && !hasReferenceMedia.value
})
const currentShotAspectRatio = computed(() => {
  const saved = detail.value?.generationSettings?.aspectRatio
  if (saved) return saved
  if (firstFrameSource.value && modelId.value === 'doubao-seedance-2-5-260628') return 'adaptive'
  return params.aspectRatio
})
const audioStrategyOptions = [{ value: 'default', label: '由模型决定' }, { value: 'on', label: '生成声音' }, { value: 'off', label: '静音' }]
const audioStrategy = computed({ get: () => audioOutput.value === undefined ? 'default' : audioOutput.value ? 'on' : 'off', set: (value: string) => { audioOutput.value = value === 'default' ? undefined : value === 'on' } })
const storyboardAudioStrategy = computed({ get: () => storyboardVideoParams.audio === undefined ? 'default' : storyboardVideoParams.audio ? 'on' : 'off', set: (value: string) => { storyboardVideoParams.audio = value === 'default' ? undefined : value === 'on' } })
const referenceLimit = computed(() => selectedModel.value?.maxReferenceImages ?? 0)
const audioReferenceLimit = computed(() => selectedModel.value?.maxReferenceAudios ?? 3)
const videoReferenceLimit = computed(() => selectedModel.value?.maxReferenceVideos ?? 3)
const firstFrameOptions = computed(() => [
  ...assets.value.filter((asset) => asset.category === 'image').map((asset) => ({ value: `asset:${asset.id}`, label: `素材首帧 · ${asset.label}` })),
  ...completedGenerations.value.filter((generation) => generation.lastFrameUrl).map((generation) => {
    const shotIndex = detail.value ? detail.value.shots.findIndex((shot) => shot.shotId === generation.shotId) : -1
    return {
      value: `generation:${generation.generationId}`,
      label: `尾帧 · 镜头 ${shotIndex + 1} 版本 ${generation.attemptNo}`
    }
  })
])
const promptAssetIds = computed(() => uniqueAssetIds(promptParts.value))
const allReferenceImageIds = computed(() => promptAssetIds.value.filter((id) => assetCategoryOf(id) === 'image'))
const allReferenceAudioIds = computed(() => promptAssetIds.value.filter((id) => assetCategoryOf(id) === 'audio'))
const allReferenceVideoAssetIds = computed(() => promptAssetIds.value.filter((id) => assetCategoryOf(id) === 'video'))
const allReferenceVideoUrls = computed(() => {
  const urls = allReferenceVideoAssetIds.value.map((id) => assets.value.find((asset) => asset.id === id)?.contentUrl || '').filter(Boolean)
  for (const url of uniqueVideoUrls(promptParts.value)) if (!urls.includes(url)) urls.push(url)
  return urls
})
const hasReferenceMedia = computed(() => allReferenceImageIds.value.length + allReferenceAudioIds.value.length + allReferenceVideoUrls.value.length > 0)
const missingAssetIds = computed(() => promptAssetIds.value.filter((id) => !assets.value.some((asset) => asset.id === id)))
const promptTextValue = computed(() => compilePromptText(promptParts.value))
const activeSetName = computed(() => detail.value?.name || sets.value.find((item) => item.setId === activeSetId.value)?.name || '')
const storyboardTextModelOptions = ref<Array<{ value: string; label: string }>>([])
const editorModels = ref<PlaygroundVideoModelOption[]>([])
const editorModelsLoading = ref(false)
let editorCatalogRequest = 0
const storyboardVideoModel = computed(() => editorModels.value.find((model) => model.modelId === storyboardVideoModelId.value))
const storyboardBatchSummary = computed(() => {
  const params = storyboard.value?.videoParams || storyboardShots.value[0]?.input.params
  const plan = storyboard.value?.durationPlan
  return params ? `${params.aspectRatio} · ${params.resolution}${plan ? ` · 单镜 ${plan.min}–${plan.max} 秒` : ''}` : ''
})
const hasFixedSetFormat = computed(() => Boolean(detail.value?.generationSettings && detail.value.generationSettings.aspectRatio !== 'adaptive'))
const hasStoryboardToReview = computed(() => Boolean(storyboard.value || storyboardPending()[activeSetId.value || '']))
const canSplitStoryboard = computed(() => Boolean(!storyboardSubmitting.value && (hasStoryboardToReview.value || (!detail.value?.shots.length && detail.value?.script?.trim() && assets.value.length && detail.value?.apiKeyId && hasFixedSetFormat.value))))
const canStartStoryboard = computed(() => Boolean(activeSetId.value && detail.value && !detail.value.shots.length && hasFixedSetFormat.value && !storyboardSubmitting.value))
const canAcceptStoryboard = computed(() => Boolean(detail.value && !detail.value.shots.length && storyboardShots.value.length > 0 && storyboardShots.value.every((shot) => cleanShotTitle(shot.title) && storyboardPrompt(shot).trim() && shot.input.params.duration >= (storyboard.value?.durationPlan?.min || 1) && shot.input.params.duration <= (storyboard.value?.durationPlan?.max || 30) && !storyboardMediaIssue(shot))))
const canSaveSet = computed(() => Boolean(setEditor.name.trim() && setEditor.brief.trim() && setEditor.script.trim() && setEditor.apiKeyId && storyboardTextModelOptions.value.some(option => option.value === storyboardTextModelId.value) && storyboardVideoModel.value && storyboardVideoParams.aspectRatio !== 'adaptive' && (storyboardVideoModel.value.aspectRatios?.length ? storyboardVideoModel.value.aspectRatios : [storyboardVideoModel.value.params.aspectRatio]).includes(storyboardVideoParams.aspectRatio) && (storyboardVideoModel.value.resolutions?.length ? storyboardVideoModel.value.resolutions : [storyboardVideoModel.value.params.resolution]).includes(storyboardVideoParams.resolution) && Number.isInteger(storyboardDurationMin.value) && Number.isInteger(storyboardDurationMax.value) && storyboardDurationMin.value >= (storyboardVideoModel.value.minDuration || storyboardVideoModel.value.params.duration) && storyboardDurationMax.value <= (storyboardVideoModel.value.maxDuration || storyboardVideoModel.value.params.duration) && storyboardDurationMin.value <= storyboardDurationMax.value))
const canSaveAsset = computed(() => Boolean(activeSetId.value && assetEditor.label.trim() && assetEditor.description.trim() && (assetEditor.assetId || (assetEditor.category === 'video' ? isVideoAssetURL(assetEditor.videoUrl) : Boolean(assetEditor.file)))))
const completedGenerations = computed(() => detail.value?.shots.flatMap((shot) => shot.generations).filter((generation) => generation.status === 'completed') || [])
const inputConflict = computed(() => {
  if (!selectedModel.value) return ''
  const firstFrame = firstFrameSource.value
  const aspectRatio = currentShotAspectRatio.value
  const resolution = detail.value?.generationSettings?.resolution || params.resolution
  const minDuration = selectedModel.value.minDuration ?? selectedModel.value.params.duration
  const maxDuration = selectedModel.value.maxDuration ?? selectedModel.value.params.duration
  if (!Number.isInteger(params.duration) || params.duration < minDuration || params.duration > maxDuration) return `当前型号支持 ${minDuration}–${maxDuration} 秒，请调整时长`
  if (!(selectedModel.value.aspectRatios?.length ? selectedModel.value.aspectRatios : [selectedModel.value.params.aspectRatio]).includes(aspectRatio) || !(selectedModel.value.resolutions?.length ? selectedModel.value.resolutions : [selectedModel.value.params.resolution]).includes(resolution)) return `视频集的画幅或分辨率与当前型号不一致，请更换型号或编辑视频集设置`
  if (allReferenceImageIds.value.length > referenceLimit.value) return `当前型号最多接收 ${referenceLimit.value} 张参考图`
  if (allReferenceAudioIds.value.length) {
    if (audioReferenceLimit.value <= 0) return '当前型号不支持参考音频，请移除或切换到支持型号'
    if (allReferenceAudioIds.value.length > audioReferenceLimit.value) return `参考音频最多 ${audioReferenceLimit.value} 条`
  }
  if (allReferenceVideoUrls.value.length) {
    if (videoReferenceLimit.value <= 0) return '当前型号不支持参考视频，请移除或切换到支持型号'
    if (allReferenceVideoUrls.value.length > videoReferenceLimit.value) return `参考视频最多 ${videoReferenceLimit.value} 条`
  }
  if (missingAssetIds.value.length) return '参考素材已失效，请移除后重新选择或上传'
  const audioIssue = referenceAudioDurationIssue(allReferenceAudioIds.value, selectedModel.value.audioReferenceRequiresImage ? 15 : 30)
  if (audioIssue) return audioIssue
  if (selectedModel.value?.audioReferenceRequiresImage && allReferenceAudioIds.value.length && !allReferenceImageIds.value.length && !allReferenceVideoUrls.value.length) return '当前型号的参考音频必须同时包含至少一张参考图或一条参考视频'
  if (firstFrame && !selectedModel.value?.supportsFirstFrame) return '当前型号不支持首帧输入，请切换型号或清除首帧'
  if (firstFrame && selectedModel.value.modelId === 'doubao-seedance-2-5-260628' && aspectRatio !== 'adaptive') return 'Seedance 2.5 使用指定首帧需要自适应画幅，请清除首帧或更换型号'
  if (firstFrame && hasReferenceMedia.value) return '首帧不能与参考素材同时使用，请调整素材用途'
  if (audioOutput.value !== undefined && !selectedModel.value?.supportsAudioOutput) return '当前型号不支持声音设置，请切换型号或取消该设置'
  if (firstFrame?.source === 'asset' && !assets.value.some((asset) => asset.id === firstFrame.assetId && asset.category === 'image')) return '首帧素材已失效，请重新选择'
  if (firstFrame?.source === 'generation_last_frame' && !completedGenerations.value.some((generation) => generation.generationId === firstFrame.sourceGenerationId && generation.lastFrameUrl)) return '尾帧来源已失效，请重新选择'
  return ''
})

onMounted(async () => {
  await Promise.all([loadCatalog(), loadSets()])
  if (!composerOpen.value && !activeSetId.value && sets.value[0]) await selectSet(sets.value[0].setId)
  await restorePendingSubmission()
})
// KeepAlive 下离开页面必须停止网络轮询，避免后台持续请求；回到页面时按当前
// 详情里的 pending 任务续轮（与 PlaygroundImageView 的激活期轮询一致）。
function stopNetworkPolling(): void {
  for (const timer of activePollers.values()) window.clearTimeout(timer)
  activePollers.clear()
  if (storyboardPollTimer) window.clearTimeout(storyboardPollTimer)
  storyboardPollTimer = undefined
}
function resumeNetworkPolling(): void {
  if (detail.value) {
    for (const shot of detail.value.shots) {
      for (const generation of shot.generations) {
        if (isPending(generation.status)) schedulePoll(generation)
      }
    }
  }
  if (storyboard.value?.status === 'running' && activeSetId.value) {
    scheduleStoryboardPoll(activeSetId.value, storyboard.value.requestId)
  }
}
onActivated(resumeNetworkPolling)
onDeactivated(stopNetworkPolling)
onBeforeUnmount(() => {
  for (const timers of simulationTimers.values()) timers.forEach((timer) => window.clearTimeout(timer))
  stopNetworkPolling()
  clearPreview()
})

async function loadCatalog(): Promise<void> {
  if (keysLoading.value) return
  keysLoading.value = true
  try {
    const activeKeys: ApiKeySummary[] = []
    for (let page = 1; ; page++) {
      const result = await api.myApiKeys.list({ page, pageSize: 100, status: 'active' })
      activeKeys.push(...result.items.filter((key) => key.status === 'active' && (!key.expiresAt || Date.parse(key.expiresAt) > Date.now())))
      if (!(result.hasMore ?? result.page * result.pageSize < result.total)) break
    }
    const firstLoad = !keysLoaded.value
    keys.value = activeKeys
    keysLoaded.value = true
    rejectedKeys.clear()
    if (firstLoad && !apiKeyId.value && activeKeys[0]) await changeKey(activeKeys[0].id)
    else if (apiKeyId.value && keyUnavailable(apiKeyId.value)) {
      await changeKey()
    }
  } catch (error) { errorMessage.value = extractApiErrorMessage(error, '加载 API Key 失败') }
  finally { keysLoading.value = false }
}

async function refreshWorkbench(): Promise<void> {
  await loadCatalog()
  await loadSets()
}

function keyUnavailable(keyId: string): boolean {
  return Boolean(keyId && (rejectedKeys.has(keyId) || (keysLoaded.value && !keys.value.some((key) => key.id === keyId))))
}

function workbenchErrorCode(error: unknown): string | undefined {
  if (error instanceof PlaygroundStreamHttpError) return error.code
  return (error as { response?: { data?: { code?: string } } } | undefined | null)?.response?.data?.code
}

function canRetrieveVideo(generation: PlaygroundVideoGeneration): boolean {
  return generation.status === 'completed' && (Boolean(generation.archived) || (!generation.expired && !keyUnavailable(generation.inputs.apiKeyId)))
}

async function changeKey(value?: string): Promise<void> {
  const request = ++catalogRequest
  const sameKey = apiKeyId.value === value
  apiKeyId.value = value
  if (!sameKey) modelId.value = undefined
  keyModels.value = []
  modelsLoading.value = Boolean(value)
  modelLoadError.value = ''
  errorMessage.value = ''
  if (!value) return
  try {
    const models = await api.playground.videosModels(value)
    if (request !== catalogRequest) return
    keyModels.value = models
  } catch (error) {
    if (request === catalogRequest) modelLoadError.value = extractApiErrorMessage(error, '加载视频模型失败')
  } finally {
    if (request === catalogRequest) modelsLoading.value = false
  }
}


function applyModelDefaults(): void {
  const selected = keyModels.value.find((model) => model.modelId === modelId.value)
  if (selected) {
    // 保存的分镜保留规划时长和集级规格。
    const duration = targetShotId.value && params.duration > 0 ? params.duration : selected.params.duration
    const aspectRatio = detail.value?.generationSettings?.aspectRatio || params.aspectRatio || selected.params.aspectRatio
    const resolution = detail.value?.generationSettings?.resolution || params.resolution || selected.params.resolution
    Object.assign(params, selected.params, { duration, aspectRatio, resolution })
  }
}

async function loadSets(): Promise<void> {
  setsLoading.value = true
  try {
    sets.value = await api.playground.videosSets()
    if (activeSetId.value && sets.value.some((item) => item.setId === activeSetId.value)) await loadSet(activeSetId.value)
  } catch (error) { errorMessage.value = extractApiErrorMessage(error, '加载视频集失败') }
  finally { setsLoading.value = false }
}

async function selectSet(setId?: string): Promise<void> {
  if (activeSetId.value === setId) return
  saveDraft(activeSetId.value)
  activeSetId.value = setId
  exportOpen.value = false
  exportPreview.value = undefined
  storyboardOpen.value = false
  if (storyboardPollTimer) window.clearTimeout(storyboardPollTimer)
  storyboard.value = undefined
  simulatedStoryboardID.value = undefined
  storyboardShots.value = []
  detail.value = undefined
  assets.value = []
  uploadError.value = ''
  restoreDraft(setId)
  if (!setId) return
  await loadSet(setId)
  if (activeSetId.value === setId) restoreDraft(setId)
}

function saveDraft(setId?: string): void {
  draftsBySet.set(setId || '', {
    title: composerShotTitle.value,
    promptParts: promptParts.value.map((part) => ({ ...part })),
    modelId: modelId.value,
    params: { ...params },
    audioOutput: audioOutput.value,
    firstFrame: firstFrameSource.value ? { ...firstFrameSource.value } : undefined,
    independentOpening: independentOpening.value,
    targetShotId: targetShotId.value,
    replayFromGenerationId: replayFromGenerationId.value,
    missingAssets: [...draftMissingAssets.value]
  })
}

function restoreDraft(setId?: string): void {
  const draft = draftsBySet.get(setId || '')
  composerShotTitle.value = draft?.title || ''
  const parts = draft?.promptParts || [{ type: 'text' as const, text: '' }]
  // 旧草稿的独立参考列表并入提示词，统一由 @ImageN/@AudioN/@VideoN 表达。
  setPromptParts(mergeReferenceParts(parts, draft?.referenceIds, draft?.referenceAudioIds, []))
  modelId.value = draft?.modelId
  Object.assign(params, draft?.params || { duration: 0, aspectRatio: '', resolution: '' })
  audioOutput.value = draft?.audioOutput
  firstFrameSource.value = draft?.firstFrame ? { ...draft.firstFrame } : undefined
  independentOpening.value = Boolean(draft?.independentOpening)
  firstFrameSelection.value = firstFrameSource.value?.source === 'asset'
    ? `asset:${firstFrameSource.value.assetId}`
    : firstFrameSource.value?.source === 'generation_last_frame' ? `generation:${firstFrameSource.value.sourceGenerationId}` : undefined
  targetShotId.value = draft?.targetShotId
  replayFromGenerationId.value = draft?.replayFromGenerationId
  draftMissingAssets.value = [...(draft?.missingAssets || [])]
}

async function loadSet(setId: string): Promise<void> {
  try {
    const nextDetail = await api.playground.videosSet(setId)
    if (activeSetId.value !== setId) return
    detail.value = nextDetail
    if (apiKeyId.value !== nextDetail.apiKeyId) await changeKey(nextDetail.apiKeyId)
    if (activeSetId.value !== setId) return
    await loadAssets(setId)
    if (activeSetId.value !== setId) return
    for (const shot of nextDetail.shots) for (const generation of shot.generations) {
      if (isPending(generation.status)) schedulePoll(generation)
    }
  } catch (error) { errorMessage.value = extractApiErrorMessage(error, '加载视频集详情失败') }
}

async function loadAssets(setId: string): Promise<void> {
  assetsLoading.value = true
  try {
    const nextAssets = await api.playground.videosAssets(setId)
    if (activeSetId.value === setId) assets.value = nextAssets
  } catch (error) {
    if (activeSetId.value === setId) { assets.value = []; uploadError.value = extractApiErrorMessage(error, '加载集内素材失败') }
  } finally { if (activeSetId.value === setId) assetsLoading.value = false }
}

async function createSet(): Promise<void> {
  saveDraft(activeSetId.value)
  setEditorMode.value = 'create'
  setEditor.name = ''
  setEditor.brief = ''
  setEditor.script = ''
  setEditor.apiKeyId = apiKeyId.value || ''
  storyboardTextModelId.value = undefined
  storyboardVideoModelId.value = undefined
  storyboardVideoParams.aspectRatio = ''
  storyboardVideoParams.resolution = ''
  setEditorOpen.value = true
  void loadEditorModels(false)
}

// 上传限额与后端 videoWorkbenchAssetMaxBytes / videoWorkbenchAudioMaxBytes 对齐（设计 §7.2）。
const assetImageMaxBytes = 10 * 1024 * 1024
const assetAudioMaxBytes = 8 * 1024 * 1024

function assetFileSizeError(file: File): string {
  if (file.size === 0) return '素材文件不能为空'
  if (file.type.startsWith('audio/')) return file.size > assetAudioMaxBytes ? '音频不能超过 8 MiB' : ''
  if (file.type.startsWith('image/')) return file.size > assetImageMaxBytes ? '图片不能超过 10 MiB' : ''
  return file.size > assetImageMaxBytes ? '素材不能超过 10 MiB' : ''
}

function assetCategoryLabel(category: 'image' | 'audio' | 'video'): string {
  return category === 'image' ? '图片' : category === 'audio' ? '音频' : '参考视频'
}

function isVideoAssetURL(value: string): boolean {
  return /^https?:\/\/[^\s/]+/i.test(value.trim())
}

function assetFileMatchesCategory(file: File, category: 'image' | 'audio' | 'video'): string {
  if (category === 'video') return '参考视频请填写公网 URL，不支持上传本地文件'
  if (category === 'audio' && !file.type.startsWith('audio/')) return '当前类型是音频，请选择 WAV 或 MP3 文件'
  if (category === 'image' && !file.type.startsWith('image/')) return '当前类型是图片，请选择 PNG、JPEG 或 WebP 文件'
  return ''
}

/** 素材弹窗内选择文件：只接收并校验，返回 false 阻断 antd 自动上传。 */
function handleAssetFile(file: File): boolean {
  uploadError.value = ''
  const mismatch = assetFileMatchesCategory(file, assetEditor.category)
  if (mismatch) {
    uploadError.value = mismatch
    return false
  }
  const error = assetFileSizeError(file)
  if (error) {
    uploadError.value = error
    return false
  }
  assetEditor.file = file
  if (!assetEditor.label) assetEditor.label = file.name.replace(/\.[^.]+$/, '') || file.name
  return false
}

function onAssetCategoryChange(): void {
  assetEditor.file = undefined
  assetEditor.videoUrl = ''
  uploadError.value = ''
}

function openAssetEditor(asset?: PlaygroundVideoAsset): void {
  uploadError.value = ''
  assetEditor.assetId = asset?.id
  assetEditor.category = asset?.category === 'audio' ? 'audio' : asset?.category === 'video' ? 'video' : 'image'
  assetEditor.file = undefined
  assetEditor.videoUrl = ''
  assetEditor.label = asset?.label || ''
  assetEditor.description = asset?.description || ''
  assetEditorOpen.value = true
}

async function saveAsset(): Promise<void> {
  if (!activeSetId.value || !canSaveAsset.value) return
  const setId = activeSetId.value
  uploadLoading.value = true
  uploadError.value = ''
  try {
    if (assetEditor.assetId) {
      const updated = await api.playground.videosUpdateAsset(setId, assetEditor.assetId, { label: assetEditor.label.trim(), description: assetEditor.description.trim() })
      if (activeSetId.value !== setId) return
      assets.value = assets.value.map((asset) => asset.id === updated.id ? updated : asset)
    } else if (assetEditor.category === 'video') {
      const created = await api.playground.videosCreateVideoAsset(setId, { label: assetEditor.label.trim(), description: assetEditor.description.trim(), url: assetEditor.videoUrl.trim() })
      if (activeSetId.value !== setId) return
      assets.value = [...assets.value.filter((asset) => asset.id !== created.id), created]
    } else if (assetEditor.file) {
      const created = await api.playground.videosUploadAsset(setId, assetEditor.file, assetEditor.label.trim(), assetEditor.description.trim())
      if (activeSetId.value !== setId) return
      assets.value = [...assets.value.filter((asset) => asset.id !== created.id), created]
    }
    assetEditorOpen.value = false
    message.success('素材信息已保存')
  } catch (error) { uploadError.value = extractApiErrorMessage(error, '保存素材失败') }
  finally { uploadLoading.value = false }
}

async function openStoryboard(): Promise<void> {
  if (!detail.value || !activeSetId.value) return
  const setId = activeSetId.value
  const keyId = detail.value.apiKeyId
  storyboardOpen.value = true
  storyboardError.value = ''
  const pendingIntent = storyboardPending()[setId]
  if (pendingIntent && (!storyboard.value || storyboard.value.requestId !== pendingIntent.requestId)) {
    storyboard.value = { requestId: pendingIntent.requestId, status: 'running', shots: [] }
    await refreshStoryboard()
  }
  if (activeSetId.value !== setId || !keyId) return
  const settings = detail.value?.generationSettings
  if (settings) {
    storyboardTextModelId.value = settings.textModelId
    storyboardVideoModelId.value = settings.videoModelId
    Object.assign(storyboardVideoParams, { duration: settings.durationMin, aspectRatio: settings.aspectRatio, resolution: settings.resolution, audio: settings.audio })
    storyboardDurationMin.value = settings.durationMin
    storyboardDurationMax.value = settings.durationMax
  }
  if (!pendingIntent && !storyboard.value) await startStoryboard()
}

async function startStoryboard(): Promise<void> {
  const settings = detail.value?.generationSettings
  if (!activeSetId.value || !settings || !canStartStoryboard.value) return
  storyboardSubmitting.value = true
  storyboardError.value = ''
  const setId = activeSetId.value
  const requestId = crypto.randomUUID()
  if (simulateVideo) {
    const existing = detail.value?.shots || []
    const batchParams: PlaygroundVideoParams = { duration: settings.durationMin, aspectRatio: settings.aspectRatio, resolution: settings.resolution, audio: settings.audio }
    const makeInput = (draft: PlaygroundVideoGenerationInput | undefined, description: string): PlaygroundVideoGenerationInput => ({
      apiKeyId: detail.value?.apiKeyId || '',
      modelId: settings.videoModelId,
      promptParts: draft?.promptParts || [{ type: 'text', text: description }],
      params: { ...batchParams, duration: Math.max(settings.durationMin, Math.min(settings.durationMax, draft?.params.duration ?? settings.durationMin)) },
      inputs: draft?.inputs
    })
    const shots = existing.length
      ? existing.map((shot) => ({
          title: displayedShotTitle(shot),
          scriptExcerpt: shot.scriptExcerpt || '',
          input: makeInput(shot.draftInput, shot.title || ''),
          missingAssets: shot.draftInput?.missingAssets || []
        }))
      : Array.from({ length: 3 }, (_, index) => ({
          title: summarizeShotTitle(detail.value?.script?.split(/(?<=[。！？])/u).filter(Boolean)[index] || ''),
          scriptExcerpt: detail.value?.script?.split(/(?<=[。！？])/u).filter(Boolean)[index] || '根据故事规划第' + (index + 1) + '个镜头',
          input: makeInput(undefined, (detail.value?.brief || '') + '，镜头 ' + (index + 1) + '，保持角色和场景连续。'),
          missingAssets: []
        }))
    simulatedStoryboardID.value = requestId
    storyboard.value = { requestId, status: 'ready', shots, videoModelId: settings.videoModelId, videoParams: batchParams, durationPlan: { min: settings.durationMin, max: settings.durationMax }, message: '模拟候选仅供预览' }
    storyboardShots.value = copyStoryboardShots(setId, storyboard.value)
    storyboardSubmitting.value = false
    return
  }
  const pending = storyboardPending()
  const intent = { requestId }
  pending[setId] = intent
  localStorage.setItem(storyboardPendingStorageKey.value, JSON.stringify(pending))
  try {
    const result = await api.playground.videosStoryboard(setId, intent)
    if (activeSetId.value !== setId) return
    if (result.status === 'accepted') { storyboard.value = result; await finishAcceptedStoryboard(setId, requestId); return }
    storyboard.value = result
    storyboardShots.value = copyStoryboardShots(setId, result)
    scheduleStoryboardPoll(setId, requestId)
  } catch (error) {
    if (isDefinitiveClientError(error)) {
      clearStoryboardPending(setId, requestId)
    }
    if (activeSetId.value !== setId) return
    storyboardError.value = extractApiErrorMessage(error, '拆镜回执未收到，请恢复原请求')
    if (isDefinitiveClientError(error)) storyboard.value = undefined
    else {
      storyboard.value = { requestId, status: 'running', shots: [] }
      // POST 可能在网关已落库失败后才返回 502；只查询原请求，不重复派发。
      void refreshStoryboard()
    }
  } finally { storyboardSubmitting.value = false }
}

async function refreshStoryboard(): Promise<void> {
  if (!activeSetId.value || !storyboard.value) return
  const setId = activeSetId.value
  const requestId = storyboard.value.requestId
  storyboardSubmitting.value = true
  try {
    const result = await api.playground.videosStoryboardStatus(setId, requestId)
    if (activeSetId.value !== setId || storyboard.value?.requestId !== requestId) return
    if (result.status === 'accepted') { await finishAcceptedStoryboard(setId, requestId); return }
    storyboard.value = result
    storyboardShots.value = copyStoryboardShots(setId, result)
    storyboardError.value = ''
    scheduleStoryboardPoll(setId, requestId)
  } catch (error) { if (activeSetId.value === setId && storyboard.value?.requestId === requestId) storyboardError.value = extractApiErrorMessage(error, '恢复拆镜请求失败') }
  finally { storyboardSubmitting.value = false }
}

function storyboardPending(): Record<string, StoryboardPendingIntent> {
  try {
    const value: unknown = JSON.parse(localStorage.getItem(storyboardPendingStorageKey.value) || '{}')
    if (!value || typeof value !== 'object' || Array.isArray(value)) return {}
    return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, typeof item === 'string' ? { requestId: item, textModelId: '' } : item])) as Record<string, StoryboardPendingIntent>
  } catch { return {} }
}
async function retryStoryboard(): Promise<void> {
  if (simulateVideo) return
  const setId = activeSetId.value
  const intent = setId ? storyboardPending()[setId] : undefined
  if (!setId || !intent?.requestId || storyboardSubmitting.value) return
  storyboardSubmitting.value = true
  try {
    const result = await api.playground.videosStoryboard(setId, intent)
    if (activeSetId.value !== setId || storyboardPending()[setId]?.requestId !== intent.requestId) return
    if (result.status === 'accepted') { await finishAcceptedStoryboard(setId, intent.requestId); return }
    storyboard.value = result
    storyboardShots.value = copyStoryboardShots(setId, result)
    storyboardError.value = ''
    scheduleStoryboardPoll(setId, intent.requestId)
  } catch (error) {
    if (activeSetId.value !== setId || storyboard.value?.requestId !== intent.requestId) return
    storyboardError.value = extractApiErrorMessage(error, '重放原拆镜请求失败')
    if (responseStatus(error) === 400) {
      try {
        const result = await api.playground.videosStoryboardStatus(setId, intent.requestId)
        if (activeSetId.value !== setId || storyboard.value?.requestId !== intent.requestId) return
        if (result.status === 'accepted') { await finishAcceptedStoryboard(setId, intent.requestId); return }
        storyboard.value = result
        storyboardShots.value = copyStoryboardShots(setId, result)
        storyboardError.value = ''
        scheduleStoryboardPoll(setId, intent.requestId)
      } catch (statusError) {
        if (responseStatus(statusError) === 404 && activeSetId.value === setId && storyboard.value?.requestId === intent.requestId) {
          clearStoryboardPending(setId, intent.requestId)
          storyboard.value = undefined
          storyboardShots.value = []
        }
      }
    }
  }
  finally { storyboardSubmitting.value = false }
}
function clearStoryboardPending(setId: string, requestId?: string): void {
  const pending = storyboardPending()
  const intent = pending[setId]
  if (requestId && intent?.requestId !== requestId) return
  if (intent) {
    try { sessionStorage.removeItem(storyboardReviewStorageKey(setId, intent.requestId)) } catch { /* 可继续清除请求记录。 */ }
  }
  delete pending[setId]
  localStorage.setItem(storyboardPendingStorageKey.value, JSON.stringify(pending))
}
function scheduleStoryboardPoll(setId: string, requestId: string): void {
  if (storyboardPollTimer) window.clearTimeout(storyboardPollTimer)
  if (storyboard.value?.status !== 'running') return
  storyboardPollTimer = window.setTimeout(() => {
    if (activeSetId.value === setId && storyboard.value?.requestId === requestId) void refreshStoryboard()
  }, 3000)
}

function storyboardPrompt(shot: PlaygroundStoryboardShot): string {
  return compilePromptText(shot.input.promptParts)
}

function storyboardShotModel(shot: PlaygroundStoryboardShot): PlaygroundVideoModelOption | undefined {
  return keyModels.value.find((item) => item.modelId === (storyboard.value?.videoModelId || shot.input.modelId))
}

function showStoryboardIndependentOpening(shot: PlaygroundStoryboardShot, index: number): boolean {
  const model = storyboardShotModel(shot)
  return index > 0 && Boolean(model?.supportsFirstFrame) && shot.input.modelId !== 'doubao-seedance-2-5-260628' && !shot.input.inputs?.firstFrame && !hasPromptReferences(shot.input.promptParts)
}

function setStoryboardIndependentOpening(shot: PlaygroundStoryboardShot, checked: boolean): void {
  const inputs = shot.input.inputs ||= {}
  inputs.independentOpening = checked
}

function copyStoryboardShots(setId: string, result: PlaygroundStoryboard): PlaygroundStoryboardShot[] {
  let shots: PlaygroundStoryboardShot[] | undefined
  if (result.status === 'ready') {
    try {
      const cached: unknown = JSON.parse(sessionStorage.getItem(storyboardReviewStorageKey(setId, result.requestId)) || 'null')
      if (Array.isArray(cached)) {
        shots = cached as PlaygroundStoryboardShot[]
      }
    } catch { /* 使用服务端原候选。 */ }
  }
  if (!shots) shots = JSON.parse(JSON.stringify(result.shots || [])) as PlaygroundStoryboardShot[]
  // 旧候选把参考音频放在独立列表；统一并入提示词，让审核界面直接显示编号。
  for (const shot of shots) {
    shot.input.promptParts = mergeReferenceParts(shot.input.promptParts || [], shot.input.inputs?.referenceAssetIds, shot.input.inputs?.referenceAudioAssetIds, shot.input.inputs?.referenceVideoUrls, shot.input.inputs?.referenceVideoAssetIds)
    applyDerivedMediaInputs(shot.input)
  }
  return shots
}

function selectStoryboardVideoModel(): void {
  const model = storyboardVideoModel.value
  if (!model) return
  if (!aspectRatioOptions(model).some(option => option.value !== 'adaptive' && option.value === storyboardVideoParams.aspectRatio)) storyboardVideoParams.aspectRatio = ''
  if (!resolutionOptions(model).some(option => option.value === storyboardVideoParams.resolution)) storyboardVideoParams.resolution = ''
  storyboardVideoParams.duration = model.params.duration
  storyboardVideoParams.audio = undefined
  storyboardVideoParams.returnLastFrame = model.params.returnLastFrame
  storyboardDurationMin.value = model.minDuration || model.params.duration
  storyboardDurationMax.value = model.maxDuration || model.params.duration
}

function referenceAudioDurationIssue(ids: string[], maxSeconds: number): string {
  const audio = ids.map((id) => assets.value.find((asset) => asset.id === id && asset.category === 'audio')).filter((asset): asset is PlaygroundVideoAsset => Boolean(asset))
  if (audio.some((asset) => (asset.durationMs ?? 0) < 2000) || audio.reduce((sum, asset) => sum + (asset.durationMs ?? 0), 0) > maxSeconds * 1000) return `每段参考音频至少 2 秒，总时长最多 ${maxSeconds} 秒`
  return ''
}

function storyboardAudioIds(shot: PlaygroundStoryboardShot): string[] {
  return uniqueAssetIds(shot.input.promptParts).filter((id) => assetCategoryOf(id) === 'audio')
}

function storyboardMediaIssue(shot: PlaygroundStoryboardShot): string {
  const audio = storyboardAudioIds(shot)
  const videos = referenceVideoURLs(shot.input.promptParts)
  if (audio.some((id) => !assets.value.some((asset) => asset.id === id && asset.category === 'audio'))) return '参考音频已失效，请移除或重新选择'
  const model = storyboardShotModel(shot)
  if (!model) return ''
  const audioLimit = model.maxReferenceAudios ?? 3
  const videoLimit = model.maxReferenceVideos ?? 3
  if (audio.length) {
    if (audioLimit <= 0) return '当前型号不支持参考音频，请移除或切换到支持型号'
    if (audio.length > audioLimit) return `参考音频最多 ${audioLimit} 条`
  }
  if (videos.length) {
    if (videoLimit <= 0) return '当前型号不支持参考视频，请移除或切换到支持型号'
    if (videos.length > videoLimit) return `参考视频最多 ${videoLimit} 条`
  }
  return referenceAudioDurationIssue(audio, model.audioReferenceRequiresImage ? 15 : 30)
}

function setStoryboardParts(shot: PlaygroundStoryboardShot, parts: PlaygroundVideoPromptPart[]): void {
  shot.input.promptParts = normalizePromptParts(parts)
  applyDerivedMediaInputs(shot.input)
}

function closeStoryboard(): void { storyboardOpen.value = false }

async function restartStoryboard(): Promise<void> {
  const setId = activeSetId.value
  const request = storyboard.value
  if (!setId || request?.status !== 'ready' || storyboardSubmitting.value || storyboardAccepting.value) return
  storyboard.value = undefined
  storyboardShots.value = []
  clearStoryboardPending(setId, request.requestId)
  try { sessionStorage.removeItem(storyboardReviewStorageKey(setId, request.requestId)) } catch { /* 新请求仍可继续。 */ }
  await startStoryboard()
}

async function finishAcceptedStoryboard(setId: string, requestId: string): Promise<void> {
  clearStoryboardPending(setId, requestId)
  try { sessionStorage.removeItem(storyboardReviewStorageKey(setId, requestId)) } catch { /* 列表仍可刷新。 */ }
  if (activeSetId.value !== setId || storyboard.value?.requestId !== requestId) return
  storyboardOpen.value = false
  storyboard.value = undefined
  storyboardShots.value = []
  await loadSets()
  message.success('分镜草稿已加入视频集')
}

function selectedGeneration(shot: PlaygroundVideoShot): PlaygroundVideoGeneration | undefined {
  return shot.generations.find(generation => generation.generationId === shot.preferredGenerationId) || shot.generations.reduce<PlaygroundVideoGeneration | undefined>((latest, generation) => !latest || generation.attemptNo > latest.attemptNo ? generation : latest, undefined)
}
function visibleGenerations(shot: PlaygroundVideoShot): PlaygroundVideoGeneration[] { const generation = selectedGeneration(shot); return generation ? [generation] : [] }
function hasShotPreview(shot: PlaygroundVideoShot): boolean {
  const generation = selectedGeneration(shot)
  return Boolean(generation && (simulationByVersion[generation.generationId] === 'completed' || canRetrieveVideo(generation)))
}
function shotInput(shot: PlaygroundVideoShot): PlaygroundVideoGenerationInput | undefined { return selectedGeneration(shot)?.inputs || shot.draftInput }
function openVersions(shot: PlaygroundVideoShot): void { versionDrawerShotId.value = shot.shotId; versionsOpen.value = true }
function versionStatus(generation: PlaygroundVideoGeneration): string { const simulated = simulationByVersion[generation.generationId]; return simulated ? `模拟${statusLabel(simulated)}` : generation.status === 'completed' && generation.tailFramePending ? '已完成 - 尾帧待补充' : statusLabel(generation.status) }
function isActiveVersion(generation: PlaygroundVideoGeneration): boolean { const simulated = simulationByVersion[generation.generationId]; return simulated ? simulated === 'queued' || simulated === 'running' : isPending(generation.status) }
function canGenerateShot(shot: PlaygroundVideoShot): boolean { const generation = selectedGeneration(shot); return generation ? generation.status === 'pending' && !simulationByVersion[generation.generationId] : Boolean(shot.draftInput) }
async function chooseVersion(generation: PlaygroundVideoGeneration): Promise<void> {
  const shot = versionDrawerShot.value
  if (!shot) return
  generateConfirmations.delete(shot.shotId)
  try { await api.playground.videosPreferred(shot.shotId, generation.generationId); if (activeSetId.value === generation.setId) await loadSet(generation.setId) }
  catch (error) { errorMessage.value = extractApiErrorMessage(error, '选择版本失败') }
}
async function deleteVersion(generation: PlaygroundVideoGeneration): Promise<void> {
  try {
    await api.playground.videosDeleteVersion(generation.generationId)
    if (activeSetId.value === generation.setId) await loadSet(generation.setId)
    message.success(`V${generation.attemptNo} 已删除`)
  } catch (error) { message.error(extractApiErrorMessage(error, '删除版本失败')) }
}
async function startRegenerate(version: PlaygroundVideoGeneration): Promise<void> {
  if (regenerateLoadingId.value) return
  const setId = activeSetId.value
  regenerateLoadingId.value = version.generationId
  try {
    const snapshot = await api.playground.videosGenerationSnapshot(version.generationId)
    if (activeSetId.value !== setId) return
    regenerateSnapshot.value = snapshot
    regenerateOpen.value = true
  } catch (error) { message.error(extractApiErrorMessage(error, '读取版本输入快照失败')) }
  finally { regenerateLoadingId.value = undefined }
}
async function confirmRegenerate(): Promise<void> {
  const snapshot = regenerateSnapshot.value
  if (!snapshot || regenerateApplying.value) return
  if (!detail.value || snapshot.setId !== detail.value.setId) { message.error('视频集已切换，未回填'); return }
  regenerateApplying.value = true
  try {
    const applied = await applyInputToEditor(snapshot.inputs, snapshot.shotId, snapshot.generationId)
    if (!applied) { message.error('视频集已切换，未回填'); return }
    versionsOpen.value = false
    regenerateOpen.value = false
    regenerateSnapshot.value = undefined
    openComposer()
  } finally { regenerateApplying.value = false }
}
function snapshotCategoryLabel(category: string): string {
  return category === 'image' || category === 'audio' || category === 'video' ? assetCategoryLabel(category) : category
}
async function abandonVersion(generation: PlaygroundVideoGeneration): Promise<void> {
  try {
    await api.playground.videosAbandon(generation.generationId)
    stoppedPollEpoch.set(generation.generationId, (stoppedPollEpoch.get(generation.generationId) || 0) + 1)
    const timer = activePollers.get(generation.generationId)
    if (timer !== undefined) window.clearTimeout(timer)
    activePollers.delete(generation.generationId)
    if (activeSetId.value === generation.setId) await loadSet(generation.setId)
    message.success('已放弃本地跟踪')
  } catch (error) { message.error(extractApiErrorMessage(error, '放弃本地跟踪失败')) }
}
async function stopVersion(generation: PlaygroundVideoGeneration): Promise<void> {
  if (simulateVideo) { for (const timer of simulationTimers.get(generation.generationId) || []) window.clearTimeout(timer); simulationTimers.delete(generation.generationId); simulationByVersion[generation.generationId] = 'stopped'; return }
  try {
    const stopped = await api.playground.videosStopGeneration(generation.generationId)
    stoppedPollEpoch.set(generation.generationId, (stoppedPollEpoch.get(generation.generationId) || 0) + 1)
    const timer = activePollers.get(generation.generationId)
    if (timer !== undefined) window.clearTimeout(timer)
    activePollers.delete(generation.generationId)
    upsertGeneration(stopped)
  }
  catch (error) { errorMessage.value = extractApiErrorMessage(error, '停止生成失败') }
}

async function acceptStoryboard(): Promise<void> {
  if (!activeSetId.value || !storyboard.value || !canAcceptStoryboard.value) return
  if (storyboard.value.requestId === simulatedStoryboardID.value) return
  const setId = activeSetId.value
  const requestId = storyboard.value.requestId
  storyboardAccepting.value = true
  try {
    const shots = storyboardShots.value.map((shot) => {
      const input = { ...shot.input, inputs: { ...shot.input.inputs } }
      applyDerivedMediaInputs(input)
      return { ...shot, input }
    })
    await api.playground.videosAcceptStoryboard(setId, requestId, stripLegacyWorkbenchFields(shots))
    await finishAcceptedStoryboard(setId, requestId)
  } catch (error) { if (activeSetId.value === setId) storyboardError.value = extractApiErrorMessage(error, '加入分镜失败，请刷新并重新审核') }
  finally { storyboardAccepting.value = false }
}

async function openExportPreview(downloadWhenReady = false): Promise<void> {
  const setId = activeSetId.value
  if (!setId || exportLoading.value) return
  exportLoading.value = true
  exportError.value = ''
  try {
    const result = await api.playground.videosExportPreview(setId)
    if (activeSetId.value !== setId) return
    exportPreview.value = result
    if (downloadWhenReady && result.ready && exportIssues.value.length === 0) {
      await downloadSetExport()
    } else {
      exportOpen.value = true
    }
  } catch (error) {
    if (activeSetId.value !== setId) return
    exportError.value = extractApiErrorMessage(error, '检查导出条件失败')
    exportPreview.value = undefined
    exportOpen.value = true
  }
  finally { exportLoading.value = false }
}

async function retryArchive(generationId: string): Promise<void> {
  try { await api.playground.videosArchive(generationId); if (exportOpen.value) await openExportPreview(); if (activeSetId.value) await loadSet(activeSetId.value); message.success('视频文件已保存') }
  catch (error) { if (exportOpen.value) exportError.value = extractApiErrorMessage(error, '重试归档失败'); else errorMessage.value = extractApiErrorMessage(error, '重试归档失败') }
}

async function uploadTailFrame(generation: PlaygroundVideoGeneration, file: File): Promise<boolean> {
  if (!generation.tailFramePending || tailFrameUploadingId.value) return false
  if (!file.type.startsWith('image/')) {
    message.error('尾帧必须是图片文件')
    return false
  }
  tailFrameUploadingId.value = generation.generationId
  try {
    const updated = await api.playground.videosUploadLastFrame(generation.generationId, file)
    upsertGeneration(updated)
    message.success('尾帧已补充')
  } catch (error) {
    message.error(extractApiErrorMessage(error, '补传尾帧失败'))
  } finally {
    tailFrameUploadingId.value = undefined
  }
  return false
}

async function downloadSetExport(): Promise<void> {
  const setId = activeSetId.value
  if (!setId) return
  const filename = `${activeSetName.value || '视频集'}.zip`
  exportLoading.value = true
  exportError.value = ''
  try {
    const url = await api.playground.videosExport(setId)
    if (activeSetId.value === setId) {
      const link = document.createElement('a')
      link.href = url
      link.download = filename
      link.click()
      exportOpen.value = false
    }
    URL.revokeObjectURL(url)
  } catch (error) {
    if (activeSetId.value !== setId) return
    exportError.value = extractApiErrorMessage(error, '导出 ZIP 失败')
    exportOpen.value = true
  }
  finally { exportLoading.value = false }
}

async function removeAsset(asset: PlaygroundVideoAsset): Promise<void> {
  const setId = activeSetId.value
  if (!setId) return
  try {
    await api.playground.videosDeleteAsset(setId, asset.id)
    if (activeSetId.value !== setId) return
    assets.value = assets.value.filter((item) => item.id !== asset.id)
    if (firstFrameSource.value?.source === 'asset' && firstFrameSource.value.assetId === asset.id) clearFirstFrame()
    message.success('素材已删除')
  } catch (error) {
    const reason = extractApiErrorMessage(error, '删除素材失败，请重试')
    message.error({ content: reason, duration: 8 })
  }
}

function assetContentUrl(asset: PlaygroundVideoAsset): string {
  // 视频素材保存的是公网 URL，不能再拼本服务基址。
  return asset.category === 'video' ? asset.contentUrl : apiUrl(asset.contentUrl)
}

function formatBytes(value: number): string {
  if (value < 1024) return `${value} B`
  if (value < 1024 * 1024) return `${Math.round(value / 1024)} KB`
  return `${(value / 1024 / 1024).toFixed(1)} MB`
}

function setPromptParts(parts: PlaygroundVideoPromptPart[]): void {
  promptParts.value = normalizePromptParts(parts)
}

function clearMissingReferences(): void {
  setPromptParts(promptParts.value.filter((part) => part.type !== 'asset' || assets.value.some((asset) => asset.id === part.assetId)))
}

function selectFirstFrame(value?: string): void {
  firstFrameSelection.value = value
  if (!value) {
    firstFrameSource.value = undefined
    return
  }
  if (value.startsWith('asset:')) firstFrameSource.value = { source: 'asset', assetId: value.slice(6) }
  else if (value.startsWith('generation:')) firstFrameSource.value = { source: 'generation_last_frame', sourceGenerationId: value.slice(11) }
}

function clearFirstFrame(): void {
  firstFrameSource.value = undefined
  firstFrameSelection.value = undefined
}

function useLastFrame(generation: PlaygroundVideoGeneration): void {
  if (!generation.lastFrameUrl) return
  firstFrameSource.value = { source: 'generation_last_frame', sourceGenerationId: generation.generationId }
  firstFrameSelection.value = `generation:${generation.generationId}`
  composerShotTitle.value = ''
  targetShotId.value = undefined
  replayFromGenerationId.value = undefined
  message.info('已选择该版本尾帧作为下一镜首帧')
  openComposer()
}

function openComposer(): void {
  errorMessage.value = ''
  composerOpen.value = true
  void nextTick(() => {
    promptEditor.value?.focus()
  })
}

function openWorkbenchComposer(): void {
  if (!detail.value) { void createSet(); return }
  if (!detail.value.apiKeyId || !detail.value.brief?.trim() || !detail.value.script?.trim()) { openSetEditor(); return }
  clearComposerInput()
  modelId.value = modelOptions.value[0]?.value
  applyModelDefaults()
  openComposer()
}

function shotStatus(shot: PlaygroundVideoShot): string {
  const generation = selectedGeneration(shot)
  return generation ? versionStatus(generation) : '待生成'
}

function cleanShotTitle(value?: string): string {
  return (value || '').trim().replace(/^(?:第\s*[0-9一二三四五六七八九十百]+\s*镜|镜头\s*[0-9一二三四五六七八九十百]+)\s*[：:、·.-]?\s*/, '').trim()
}

function summarizeShotTitle(value: string): string {
  const first = value.trim().split(/[\n，。！？；、,.!?;]/u)[0]?.trim()
  if (!first) return '待补标题'
  return Array.from(first).length > 18 ? Array.from(first).slice(0, 18).join('') + '…' : first
}

function displayedShotTitle(shot: PlaygroundVideoShot): string {
  const text = (shotInput(shot)?.promptParts || []).filter(part => part.type === 'text').map(part => part.text).join('')
  return cleanShotTitle(shot.title) || summarizeShotTitle(shot.scriptExcerpt || text)
}

function shotDisplayStatus(shot: PlaygroundVideoShot): PlaygroundVideoGenerationStatus {
  const version = selectedGeneration(shot)
  return version ? simulationByVersion[version.generationId] || version.status : 'pending'
}

function showDraftSummary(shot: PlaygroundVideoShot): boolean {
  return shotDisplayStatus(shot) === 'pending'
}

function shotSpecs(shot: PlaygroundVideoShot): string {
  const input = shotInput(shot)
  if (!input) return ''
  const { duration, aspectRatio, resolution } = input.params
  const settings = showDraftSummary(shot) ? detail.value?.generationSettings : undefined
  return [duration ? `${duration} 秒` : '', aspectRatioLabel(settings?.aspectRatio || aspectRatio), settings?.resolution || resolution].filter(Boolean).join(' · ')
}

function aspectRatioLabel(value: string): string {
  return value === 'adaptive' ? '自适应' : value
}

function aspectRatioOptions(model: PlaygroundVideoModelOption): Array<{ value: string; label: string }> {
  return (model.aspectRatios ?? [model.params.aspectRatio]).map(value => ({ value, label: aspectRatioLabel(value) }))
}

function resolutionOptions(model: PlaygroundVideoModelOption): Array<{ value: string; label: string }> {
  return (model.resolutions ?? [model.params.resolution]).map(value => ({ value, label: value }))
}

function shotPromptText(shot: PlaygroundVideoShot): string {
  const input = shotInput(shot)
  if (!input) return ''
  return compilePromptText(mergeReferenceParts(input.promptParts || [], input.inputs?.referenceAssetIds, input.inputs?.referenceAudioAssetIds, input.inputs?.referenceVideoUrls, input.inputs?.referenceVideoAssetIds))
}

function openSimulationPreview(): void { simulationPreviewOpen.value = true }

function generationContinuityDescription(shot: PlaygroundVideoShot): string {
  const input = shotInput(shot)
  const model = keyModels.value.find(item => item.modelId === input?.modelId)
  const shots = detail.value?.shots || []
  const index = shots.findIndex(item => item.shotId === shot.shotId)
  if (!detail.value?.generationSettings || !input || index <= 0) return ''
  if (!model) return '当前型号能力尚不可用，请刷新后重试。'
  if (!model.supportsFirstFrame) return ''
  const blocker = generationContinuityBlocker(shot)
  if (blocker) return blocker
  const previous = shots[index - 1]
  const version = previous && selectedGeneration(previous)
  return version ? `接镜头 ${previous.sortIndex + 1} · V${version.attemptNo} 的尾帧` : '上一镜完成并补齐尾帧后才能生成'
}

function generationContinuityBlocker(shot: PlaygroundVideoShot): string {
  const input = shotInput(shot)
  const shots = detail.value?.shots || []
  const index = shots.findIndex(item => item.shotId === shot.shotId)
  const model = keyModels.value.find(item => item.modelId === input?.modelId)
  if (!detail.value?.generationSettings || !input || index <= 0) return ''
  if (!model) return '当前型号能力尚不可用，请刷新后重试。'
  if (!model.supportsFirstFrame) return ''
  if (input.inputs?.referenceAssetIds?.length || input.inputs?.referenceAudioAssetIds?.length || input.inputs?.referenceVideoUrls?.length || hasPromptReferences(input.promptParts)) return '参考素材与自动首帧续接冲突，请编辑分镜处理素材后再生成。'
  if (input.inputs?.independentOpening) return '本镜设为独立开场，请编辑分镜后再生成。'
  if (input.modelId === 'doubao-seedance-2-5-260628' && input.params.aspectRatio !== 'adaptive') return '当前型号的首帧与整集画幅不兼容，请更换型号或调整整集设置。'
  const previous = selectedGeneration(shots[index - 1]!)
  if (input.inputs?.firstFrame && (input.inputs.firstFrame.source !== 'generation_last_frame' || input.inputs.firstFrame.sourceGenerationId !== previous?.generationId)) return '首帧不是上一镜当前版本的尾帧，请编辑分镜后再生成。'
  if (!previous || previous.status !== 'completed') return '请先完成上一镜。'
  if (!previous.lastFrameUrl) return '上一镜尾帧尚不可用，请先补充尾帧。'
  return ''
}

function captureGenerateConfirmation(shot: PlaygroundVideoShot, open: boolean): void {
  if (open) {
    const shots = detail.value?.shots || []
    const index = shots.findIndex(item => item.shotId === shot.shotId)
    const previous = index > 0 ? shots[index - 1] : undefined
    generateConfirmations.set(shot.shotId, { versionId: selectedGeneration(shot)?.generationId || '', previousGenerationId: previous && selectedGeneration(previous)?.generationId })
  }
}

function confirmStartShot(shot: PlaygroundVideoShot): void { void startShot(shot) }

async function startShot(shot: PlaygroundVideoShot): Promise<void> {
  const confirmation = generateConfirmations.get(shot.shotId)
  generateConfirmations.delete(shot.shotId)
  if (!confirmation || confirmation.versionId !== (selectedGeneration(shot)?.generationId || '') || !canGenerateShot(shot) || pendingRecovery.value || submitting.value) return
  const continuityBlocker = generationContinuityBlocker(shot)
  if (continuityBlocker) { message.warning(continuityBlocker); return }
  let version = selectedGeneration(shot)
  if (!version && shot.draftInput) {
    const setId = activeSetId.value
    try {
      version = await api.playground.videosCreateVersion(shot.shotId, { ...shot.draftInput, requestId: crypto.randomUUID() })
      if (activeSetId.value !== setId || selectedGeneration(shot)) return
      upsertGeneration(version); shot.preferredGenerationId = version.generationId
    }
    catch (error) { errorMessage.value = extractApiErrorMessage(error, '创建版本失败'); return }
  }
  if (!version) return
  const versionId = version.generationId
  if (simulateVideo) {
    const shots = detail.value?.shots || []
    const index = shots.findIndex(item => item.shotId === shot.shotId)
    const model = keyModels.value.find(item => item.modelId === version?.inputs.modelId)
    if (detail.value?.generationSettings && model?.supportsFirstFrame && (shots.some(item => shotDisplayStatus(item) === 'queued' || shotDisplayStatus(item) === 'running') || (index > 0 && shotDisplayStatus(shots[index - 1]!) !== 'completed'))) {
      errorMessage.value = '请等待上一镜完成后再生成'
      return
    }
    simulationByVersion[versionId] = 'queued'
    const running = window.setTimeout(() => { simulationByVersion[versionId] = 'running' }, 700)
    const completed = window.setTimeout(() => { simulationByVersion[versionId] = 'completed'; simulationTimers.delete(versionId) }, 1900)
    simulationTimers.set(versionId, [running, completed]); return
  }
  const pending: PendingVideoSubmission = { viewerId: authState.currentUser.value?.id || '', createdAt: Date.now(), setId: version.setId, targetShotId: shot.shotId, payload: { ...version.inputs, requestId: crypto.randomUUID(), versionId, ...(confirmation.previousGenerationId ? { expectedPreviousGenerationId: confirmation.previousGenerationId } : {}) } }
  if (!pending.viewerId) { errorMessage.value = '无法确认当前登录身份，生成请求未发送'; return }
  submitting.value = true
  errorMessage.value = ''
  try { await savePendingSubmission(pending); pendingRecovery.value = pending; upsertGeneration({ ...version, status: 'submitting' }); const receipt = await sendPendingSubmission(pending); await clearPendingSubmission(pending.viewerId); pendingRecovery.value = undefined; await handleReceipt(receipt) }
  catch (error) { await reportSubmissionError(error, pending, '提交视频生成失败'); if (activeSetId.value === version.setId) await loadSet(version.setId) }
  finally { submitting.value = false }
}

function openSetEditor(): void {
  if (!detail.value) return
  setEditorMode.value = 'edit'
  setEditor.name = detail.value.name
  setEditor.brief = detail.value.brief || ''
  setEditor.script = detail.value.script || ''
  setEditor.apiKeyId = detail.value.apiKeyId || ''
  const settings = detail.value.generationSettings
  storyboardTextModelId.value = settings?.textModelId
  storyboardVideoModelId.value = settings?.videoModelId
  Object.assign(storyboardVideoParams, { duration: settings?.durationMin || 0, aspectRatio: settings?.aspectRatio || '', resolution: settings?.resolution || '', audio: settings?.audio })
  storyboardDurationMin.value = settings?.durationMin || 0
  storyboardDurationMax.value = settings?.durationMax || 0
  setEditorOpen.value = true
  void loadEditorModels(false)
}

async function loadEditorModels(reset: boolean): Promise<void> {
  const request = ++editorCatalogRequest
  const key = setEditor.apiKeyId
  editorModels.value = []
  storyboardTextModelOptions.value = []
  if (reset) { storyboardTextModelId.value = undefined; storyboardVideoModelId.value = undefined }
  if (!key) return
  editorModelsLoading.value = true
  storyboardModelsLoading.value = true
  try {
    const [videos, texts] = await Promise.all([api.playground.videosModels(key), api.playground.videosStoryboardModels(key)])
    if (request !== editorCatalogRequest) return
    editorModels.value = videos
    storyboardTextModelOptions.value = texts.map(model => ({ value: model.modelId, label: `${model.modelId} · ${model.providerCode}` }))
  } catch (error) { if (request === editorCatalogRequest) errorMessage.value = extractApiErrorMessage(error, '加载模型失败') }
  finally { if (request === editorCatalogRequest) { editorModelsLoading.value = false; storyboardModelsLoading.value = false } }
}

async function saveSet(): Promise<void> {
  if (!canSaveSet.value) return
  const initialSetId = activeSetId.value
  setSaving.value = true
  const generationSettings = { textModelId: storyboardTextModelId.value!, videoModelId: storyboardVideoModelId.value!, aspectRatio: storyboardVideoParams.aspectRatio, resolution: storyboardVideoParams.resolution, audio: storyboardVideoParams.audio, durationMin: storyboardDurationMin.value, durationMax: storyboardDurationMax.value }
  try {
    if (setEditorMode.value === 'create') {
      const created = await api.playground.videosCreateSet({ name: setEditor.name.trim(), brief: setEditor.brief.trim(), script: setEditor.script, apiKeyId: setEditor.apiKeyId, generationSettings })
      if (activeSetId.value !== initialSetId) return
      if (!activeSetId.value) draftsBySet.set(created.setId, draftsBySet.get('')!)
      await selectSet(created.setId)
    } else if (activeSetId.value) {
      await api.playground.videosUpdateSet(activeSetId.value, {
        name: setEditor.name.trim(), brief: setEditor.brief.trim(), script: setEditor.script, apiKeyId: setEditor.apiKeyId, generationSettings
      })
      if (activeSetId.value !== initialSetId) return
    } else return
    setEditorOpen.value = false
    await loadSets()
    if (activeSetId.value) await loadSet(activeSetId.value)
    message.success(setEditorMode.value === 'create' ? '视频集已创建' : '视频集资料已保存')
  } catch (error) { errorMessage.value = extractApiErrorMessage(error, '保存视频集资料失败') }
  finally { setSaving.value = false }
}

async function deleteSet(): Promise<void> {
  const setId = activeSetId.value
  if (!setId) return
  try {
    await api.playground.videosDeleteSet(setId)
    if (activeSetId.value === setId) await selectSet()
    draftsBySet.delete(setId)
    clearStoryboardPending(setId)
    await loadSets()
    message.success('视频集已删除')
  } catch (error) { errorMessage.value = extractApiErrorMessage(error, '删除视频集失败；存在活动任务时请先放弃跟踪') }
}

async function deleteShot(shotId: string): Promise<void> {
  try {
    await api.playground.videosDeleteShot(shotId)
    if (activeSetId.value) await loadSet(activeSetId.value)
    message.success('分镜已删除')
  } catch (error) { errorMessage.value = extractApiErrorMessage(error, '删除分镜失败；存在活动版本时无法删除') }
}

function currentDraftInput(): PlaygroundVideoGenerationInput {
  const inputSnapshot: PlaygroundVideoMediaInputs = {
    ...(firstFrameSource.value ? { firstFrame: { ...firstFrameSource.value } } : {}),
    ...(independentOpening.value ? { independentOpening: true } : {})
  }
  const paramsSnapshot: PlaygroundVideoParams = { duration: params.duration, aspectRatio: currentShotAspectRatio.value, resolution: detail.value?.generationSettings?.resolution || params.resolution }
  if (audioOutput.value !== undefined) paramsSnapshot.audio = audioOutput.value
  return {
    apiKeyId: apiKeyId.value || '',
    modelId: modelId.value || '',
    promptParts: normalizePromptParts(promptParts.value),
    params: paramsSnapshot,
    inputs: Object.keys(inputSnapshot).length ? inputSnapshot : undefined,
    missingAssets: draftMissingAssets.value.filter((item) => item.trim()),
    replayFromGenerationId: replayFromGenerationId.value
  }
}

watch(() => [targetShotId.value, JSON.stringify({ ...currentDraftInput(), title: cleanShotTitle(composerShotTitle.value) })] as const, ([shotId, snapshot]) => {
  if (versionSaveIntent && (versionSaveIntent.shotId !== shotId || versionSaveIntent.snapshot !== snapshot)) versionSaveIntent = undefined
}, { flush: 'sync' })

async function saveShotDraft(): Promise<void> {
  const title = cleanShotTitle(composerShotTitle.value)
  if (draftSaving.value || !title || !promptTextValue.value.trim() || promptTextValue.value.length > 4000) return
  if (!activeSetId.value || !detail.value?.apiKeyId) { message.warning('请先创建视频集或补齐项目资料'); return }
  draftSaving.value = true
  try {
    const setId = activeSetId.value
    if (!setId) return
    if (targetShotId.value) {
      const shot = detail.value?.shots.find(item => item.shotId === targetShotId.value)
      const input = { ...currentDraftInput(), title }
      const snapshot = JSON.stringify(input)
      if (!versionSaveIntent || versionSaveIntent.shotId !== targetShotId.value || versionSaveIntent.snapshot !== snapshot) versionSaveIntent = { shotId: targetShotId.value, snapshot, requestId: crypto.randomUUID() }
      const intent = versionSaveIntent
      const version = await api.playground.videosCreateVersion(targetShotId.value, { ...input, requestId: intent.requestId })
      if (versionSaveIntent === intent) versionSaveIntent = undefined
      if (activeSetId.value === setId) { upsertGeneration(version); if (shot) shot.preferredGenerationId = version.generationId }
      await loadSets()
    } else { await api.playground.videosCreateShot(setId, { ...currentDraftInput(), title }); await loadSets() }
    composerOpen.value = false
    clearComposerInput()
    message.success('分镜草稿已保存')
  } catch (error) { errorMessage.value = extractApiErrorMessage(error, '保存分镜草稿失败') }
  finally { draftSaving.value = false }
}

async function editShotDraft(shot: PlaygroundVideoShot): Promise<void> {
  const input = shotInput(shot)
  if (input && await applyInputToEditor(input, shot.shotId)) openComposer()
}

async function sendPendingSubmission(pending: PendingVideoSubmission): Promise<PlaygroundVideoGenerationReceipt> {
  const { targetShotId: shotId } = pending
  // 旧 IndexedDB 恢复记录可能仍带已退役的剪辑音轨字段；服务端严格解码会拒绝，
  // 重放前去掉本地遗留键，业务输入本身不变。
  const payload = stripLegacyWorkbenchFields(pending.payload)
  return shotId
    ? api.playground.videosGenerateShot(shotId, payload)
    : api.playground.videosStart({ ...payload, ...(pending.setId ? { setId: pending.setId } : {}) })
}

function stripLegacyWorkbenchFields<T>(value: T): T {
  const copy = JSON.parse(JSON.stringify(value)) as Record<string, unknown>
  const clean = (target: unknown): void => {
    if (!target || typeof target !== 'object') return
    delete (target as Record<string, unknown>).offlineAudioAssetIds
    delete (target as Record<string, unknown>).offlineAudioIds
  }
  clean(copy)
  clean(copy.inputs)
  const input = copy.input
  if (input && typeof input === 'object') clean((input as Record<string, unknown>).inputs)
  return copy as T
}

async function recoverPendingSubmission(): Promise<void> {
  if (simulateVideo) return
  const pending = pendingRecovery.value
  if (!pending || pending.viewerId !== authState.currentUser.value?.id) {
    pendingRecovery.value = undefined
    return
  }
  submitting.value = true
  errorMessage.value = ''
  try {
    const receipt = await sendPendingSubmission(pending)
    await clearPendingSubmission(pending.viewerId)
    pendingRecovery.value = undefined
    await handleReceipt(receipt)
    message.success('已恢复原生成尝试')
  } catch (error) { await reportSubmissionError(error, pending, '恢复原生成提交失败；记录仍保留') }
  finally { submitting.value = false }
}

async function reportSubmissionError(error: unknown, pending: PendingVideoSubmission, fallback: string): Promise<void> {
  if (isDefinitiveClientError(error)) {
    try {
      await clearPendingSubmission(pending.viewerId)
      pendingRecovery.value = undefined
    } catch (clearError) {
      errorMessage.value = extractApiErrorMessage(clearError, '清除无效提交记录失败')
      return
    }
  }
  errorMessage.value = extractApiErrorMessage(error, fallback)
  if (pendingRecovery.value) composerOpen.value = false
}

function isDefinitiveClientError(error: unknown): boolean {
  const status = responseStatus(error)
  return status >= 400 && status < 500 && status !== 408
}

function responseStatus(error: unknown): number {
  if (!error || typeof error !== 'object' || !('response' in error)) return 0
  const response = (error as { response?: { status?: unknown } }).response
  return typeof response?.status === 'number' ? response.status : 0
}

async function restorePendingSubmission(): Promise<void> {
  const viewerId = authState.currentUser.value?.id
  if (!viewerId) return
  try {
    const pending = await readPendingSubmission(viewerId)
    if (!pending) return
    if (Date.now() - pending.createdAt > 24 * 60 * 60 * 1000) {
      await clearPendingSubmission(viewerId)
      return
    }
    pendingRecovery.value = pending
  } catch (error) { errorMessage.value = extractApiErrorMessage(error, '读取本机生成恢复记录失败') }
}

async function discardPendingSubmission(): Promise<void> {
  const viewerId = authState.currentUser.value?.id
  if (!viewerId) return
  try {
    await clearPendingSubmission(viewerId)
    pendingRecovery.value = undefined
  } catch (error) { errorMessage.value = extractApiErrorMessage(error, '清除本机恢复记录失败') }
}

function normalizePromptParts(parts: PlaygroundVideoPromptPart[]): PlaygroundVideoPromptPart[] {
  const normalized: PlaygroundVideoPromptPart[] = []
  for (const part of parts) {
    if (part.type === 'text') normalized.push({ type: 'text', text: part.text })
    else if (part.type === 'asset' && part.assetId) normalized.push({ type: 'asset', assetId: part.assetId })
    else if (part.type === 'video_url' && part.url.trim()) normalized.push({ type: 'video_url', url: part.url.trim() })
  }
  while (normalized.length > 1) {
    const first = normalized[0]
    if (first?.type !== 'text' || first.text) break
    normalized.shift()
  }
  while (normalized.length > 1) {
    const last = normalized.at(-1)
    if (last?.type !== 'text' || last.text) break
    normalized.pop()
  }
  return normalized.length ? normalized : [{ type: 'text', text: '' }]
}

function assetCategoryOf(id: string): 'image' | 'audio' | 'video' {
  const category = assets.value.find((asset) => asset.id === id)?.category
  return category === 'audio' ? 'audio' : category === 'video' ? 'video' : 'image'
}

function assetReferenceURL(id: string): string {
  return assets.value.find((asset) => asset.id === id && asset.category === 'video')?.contentUrl || ''
}

function uniqueAssetIds(parts: PlaygroundVideoPromptPart[]): string[] {
  const ids: string[] = []
  for (const part of parts) if (part.type === 'asset' && !ids.includes(part.assetId)) ids.push(part.assetId)
  return ids
}

function uniqueVideoUrls(parts: PlaygroundVideoPromptPart[]): string[] {
  const urls: string[] = []
  for (const part of parts) if (part.type === 'video_url' && !urls.includes(part.url)) urls.push(part.url)
  return urls
}

function referenceVideoURLs(parts: PlaygroundVideoPromptPart[]): string[] {
  const urls: string[] = []
  for (const part of parts) {
    const url = part.type === 'video_url'
      ? part.url
      : part.type === 'asset' && assetCategoryOf(part.assetId) === 'video' ? assetReferenceURL(part.assetId) : ''
    if (url && !urls.includes(url)) urls.push(url)
  }
  return urls
}

function hasPromptReferences(parts: PlaygroundVideoPromptPart[]): boolean {
  return parts.some((part) => part.type !== 'text')
}

// 与后端 compileWorkbenchPrompt 使用同一编号规则：图片、音频、视频各自从 1
// 开始，按首次出现顺序编号，重复引用复用同一编号；视频按出站 URL 去重。
function compilePromptText(parts: PlaygroundVideoPromptPart[]): string {
  const counters = { image: 0, audio: 0, video: 0 }
  const numbers = new Map<string, number>()
  let text = ''
  for (const part of parts) {
    if (part.type === 'text') { text += part.text; continue }
    const category = part.type === 'asset' ? assetCategoryOf(part.assetId) : 'video'
    const ref = part.type === 'asset' ? (category === 'video' ? assetReferenceURL(part.assetId) || part.assetId : part.assetId) : part.url
    const key = `${category}:${ref}`
    let number = numbers.get(key)
    if (!number) { number = ++counters[category]; numbers.set(key, number) }
    text += `@${category === 'image' ? 'Image' : category === 'audio' ? 'Audio' : 'Video'}${number}`
  }
  return text
}

// 旧版本/旧草稿把参考图、音频、视频放在独立列表；读取时追加到提示词尾部，
// 由编号规则统一表达。新写入只保留 promptParts。旧视频 URL 若已存在同地址
// 的视频素材，则直接绑定素材，避免同一 URL 出现两种引用形态。
function mergeReferenceParts(parts: PlaygroundVideoPromptPart[], imageIds?: string[], audioIds?: string[], videoUrls?: string[], videoAssetIds?: string[]): PlaygroundVideoPromptPart[] {
  const result = parts.map((part) => ({ ...part }))
  const boundAssets = new Set(uniqueAssetIds(result))
  const boundVideoURLs = new Set<string>()
  for (const id of uniqueAssetIds(result)) {
    const url = assetReferenceURL(id)
    if (url) boundVideoURLs.add(url)
  }
  for (const url of uniqueVideoUrls(result)) boundVideoURLs.add(url)
  const extra: PlaygroundVideoPromptPart[] = []
  for (const id of [...(imageIds || []), ...(audioIds || []), ...(videoAssetIds || [])]) {
    if (id && !boundAssets.has(id)) { boundAssets.add(id); extra.push({ type: 'asset', assetId: id }) }
  }
  for (const url of videoUrls || []) {
    const trimmed = url.trim()
    if (!trimmed || boundVideoURLs.has(trimmed)) continue
    boundVideoURLs.add(trimmed)
    const matched = assets.value.find((asset) => asset.category === 'video' && asset.contentUrl === trimmed)
    if (matched && !boundAssets.has(matched.id)) {
      boundAssets.add(matched.id)
      extra.push({ type: 'asset', assetId: matched.id })
    } else {
      extra.push({ type: 'video_url', url: trimmed })
    }
  }
  if (!extra.length) return result
  result.push({ type: 'text', text: ' ' })
  extra.forEach((part, index) => {
    if (index > 0) result.push({ type: 'text', text: ' ' })
    result.push(part)
  })
  return result
}

function applyDerivedMediaInputs(input: PlaygroundVideoGenerationInput): void {
  const inputs = input.inputs ||= {}
  const images: string[] = []
  const audios: string[] = []
  const videoAssets: string[] = []
  const videos: string[] = []
  for (const part of input.promptParts || []) {
    if (part.type === 'asset') {
      const category = assetCategoryOf(part.assetId)
      if (category === 'audio') { if (!audios.includes(part.assetId)) audios.push(part.assetId) }
      else if (category === 'video') {
        if (!videoAssets.includes(part.assetId)) videoAssets.push(part.assetId)
        const url = assetReferenceURL(part.assetId)
        if (url && !videos.includes(url)) videos.push(url)
      } else if (!images.includes(part.assetId)) images.push(part.assetId)
    } else if (part.type === 'video_url' && !videos.includes(part.url)) {
      videos.push(part.url)
    }
  }
  inputs.referenceAssetIds = images
  inputs.referenceAudioAssetIds = audios
  inputs.referenceVideoAssetIds = videoAssets
  inputs.referenceVideoUrls = videos
}

async function handleReceipt(receipt: PlaygroundVideoGenerationReceipt): Promise<void> {
  activeSetId.value = receipt.setId
  composerOpen.value = false
  await loadSets()
}

function upsertGeneration(generation: PlaygroundVideoGeneration): void {
  if (!detail.value || detail.value.setId !== generation.setId) return
  const shot = detail.value.shots.find((item) => item.shotId === generation.shotId)
  if (!shot) return
  const index = shot.generations.findIndex((item) => item.generationId === generation.generationId)
  if (index < 0) shot.generations.push(generation)
  else shot.generations[index] = generation
}

function schedulePoll(generation: PlaygroundVideoGeneration): void {
  if (activePollers.has(generation.generationId) || keyUnavailable(generation.inputs.apiKeyId)) return
  const timer = window.setTimeout(async () => {
    const epoch = stoppedPollEpoch.get(generation.generationId) || 0
    activePollers.delete(generation.generationId)
    if (keyUnavailable(generation.inputs.apiKeyId)) return
    try {
      const current = await api.playground.videosGeneration(generation.generationId)
      if ((stoppedPollEpoch.get(generation.generationId) || 0) !== epoch) return
      pollFailures.delete(generation.generationId)
      upsertGeneration(current)
      if (isPending(current.status)) schedulePoll(current)
    } catch (error) {
      if ((stoppedPollEpoch.get(generation.generationId) || 0) !== epoch) return
      if (workbenchErrorCode(error) === 'playground_key_not_found') {
        rejectedKeys.add(generation.inputs.apiKeyId)
        return
      }
      const failures = (pollFailures.get(generation.generationId) || 0) + 1
      pollFailures.set(generation.generationId, failures)
      if (failures >= 5) {
        errorMessage.value = '连续查询视频任务状态失败，已暂停自动轮询，请刷新状态后重试'
        return
      }
      errorMessage.value = extractApiErrorMessage(error, '查询生成状态失败')
      schedulePoll(generation)
    }
  }, 3000)
  activePollers.set(generation.generationId, timer)
}

function isPending(status: PlaygroundVideoGenerationStatus): boolean {
  return status === 'submitting' || status === 'submission_unknown' || status === 'queued' || status === 'running'
}

async function playGeneration(generation: PlaygroundVideoGeneration): Promise<void> {
  if (previewLoadingId.value || !canRetrieveVideo(generation)) return
  previewLoadingId.value = generation.generationId
  try {
    clearPreview()
    previewUrl.value = await api.playground.videosGenerationContent(generation.generationId)
    previewGeneration.value = generation
    previewOpen.value = true
  } catch (error) { showVideoContentError(generation, error, '播放视频失败') }
  finally { previewLoadingId.value = undefined }
}

function clearPreview(): void {
  if (previewUrl.value) URL.revokeObjectURL(previewUrl.value)
  previewUrl.value = ''
  previewGeneration.value = undefined
}

async function downloadGeneration(generation: PlaygroundVideoGeneration): Promise<void> {
  if (downloadLoadingId.value || !canRetrieveVideo(generation)) return
  downloadLoadingId.value = generation.generationId
  try {
    const url = await api.playground.videosGenerationDownload(generation.generationId)
    const link = document.createElement('a')
    link.href = url
    link.download = `video-${generation.generationId}.mp4`
    link.click()
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  } catch (error) { showVideoContentError(generation, error, '下载视频失败') }
  finally { downloadLoadingId.value = undefined }
}

function showVideoContentError(generation: PlaygroundVideoGeneration, error: unknown, fallback: string): void {
  const code = workbenchErrorCode(error)
  if (code === 'playground_key_not_found') {
    rejectedKeys.add(generation.inputs.apiKeyId)
    message.error('原 API Key 已不可用，无法取回视频')
    return
  }
  if (code === 'playground_artifact_expired') upsertGeneration({ ...generation, expired: true })
  message.error(extractApiErrorMessage(error, fallback))
}

async function applyInputToEditor(input: PlaygroundVideoGenerationInput, shotId: string, replayId?: string): Promise<boolean> {
  const setId = activeSetId.value
  const inputKey = keyOptions.value.find((key) => key.value === detail.value?.apiKeyId)
  const key = inputKey?.value
  const pendingCatalog = apiKeyId.value !== key || modelLoadError.value ? changeKey(key) : undefined
  const request = catalogRequest
  await pendingCatalog
  if (activeSetId.value !== setId || request !== catalogRequest) return false
  const shot = detail.value?.shots.find(item => item.shotId === shotId)
  composerShotTitle.value = shot ? displayedShotTitle(shot) : ''
  modelId.value = key ? input.modelId || undefined : undefined
  Object.assign(params, input.params, { aspectRatio: detail.value?.generationSettings?.aspectRatio || input.params.aspectRatio, resolution: detail.value?.generationSettings?.resolution || input.params.resolution })
  audioOutput.value = input.params.audio
  firstFrameSource.value = input.inputs?.firstFrame ? { ...input.inputs.firstFrame } : undefined
  independentOpening.value = Boolean(input.inputs?.independentOpening)
  firstFrameSelection.value = firstFrameSource.value?.source === 'asset'
    ? `asset:${firstFrameSource.value.assetId}`
    : firstFrameSource.value?.source === 'generation_last_frame'
      ? `generation:${firstFrameSource.value.sourceGenerationId}`
      : undefined
  const inputParts = input.promptParts || []
  draftMissingAssets.value = [...(input.missingAssets || [])]
  setPromptParts(mergeReferenceParts(inputParts, input.inputs?.referenceAssetIds, input.inputs?.referenceAudioAssetIds, input.inputs?.referenceVideoUrls, input.inputs?.referenceVideoAssetIds))
  targetShotId.value = shotId
  replayFromGenerationId.value = replayId || input.replayFromGenerationId
  return true
}

function clearComposerInput(): void {
  composerShotTitle.value = ''
  setPromptParts([{ type: 'text', text: '' }])
  draftMissingAssets.value = []
  clearFirstFrame()
  independentOpening.value = false
  targetShotId.value = undefined
  replayFromGenerationId.value = undefined
  modelId.value = undefined
  Object.assign(params, { duration: 0, aspectRatio: '', resolution: '' })
  audioOutput.value = undefined
}

function statusLabel(status: PlaygroundVideoGenerationStatus): string {
  return { pending: '待生成', stopped: '已停止', submitting: '提交中', submission_unknown: '受理情况未知', queued: '排队中', running: '生成中', completed: '已完成', failed: '失败', cancelled: '已取消', abandoned: '已放弃跟踪' }[status]
}


function formatAge(createdAt: number): string {
  const minutes = Math.max(1, Math.floor((Date.now() - createdAt) / 60000))
  return minutes < 60 ? `${minutes} 分钟` : `${Math.floor(minutes / 60)} 小时`
}

function openPendingDatabase(): Promise<IDBDatabase> {
  if (!('indexedDB' in window)) return Promise.reject(new Error('当前浏览器不支持 IndexedDB'))
  return new Promise((resolve, reject) => {
    const request = window.indexedDB.open('juhe-ai-playground-video-recovery', 1)
    request.onupgradeneeded = () => {
      if (!request.result.objectStoreNames.contains('pending')) request.result.createObjectStore('pending', { keyPath: 'viewerId' })
    }
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error || new Error('打开 IndexedDB 失败'))
  })
}

async function savePendingSubmission(pending: PendingVideoSubmission): Promise<void> {
  const db = await openPendingDatabase()
  await new Promise<void>((resolve, reject) => {
    const tx = db.transaction('pending', 'readwrite')
    tx.objectStore('pending').put(videoSubmissionSnapshot(pending))
    tx.oncomplete = () => resolve()
    tx.onerror = () => reject(tx.error || new Error('写入生成恢复记录失败'))
    tx.onabort = () => reject(tx.error || new Error('写入生成恢复记录已中止'))
  }).finally(() => db.close())
}

async function readPendingSubmission(viewerId: string): Promise<PendingVideoSubmission | undefined> {
  const db = await openPendingDatabase()
  return new Promise<PendingVideoSubmission | undefined>((resolve, reject) => {
    const tx = db.transaction('pending', 'readonly')
    const request = tx.objectStore('pending').get(viewerId)
    request.onsuccess = () => resolve(request.result as PendingVideoSubmission | undefined)
    request.onerror = () => reject(request.error || new Error('读取生成恢复记录失败'))
    tx.onerror = () => reject(tx.error || new Error('读取生成恢复记录失败'))
    tx.oncomplete = () => db.close()
  })
}

async function clearPendingSubmission(viewerId: string): Promise<void> {
  const db = await openPendingDatabase()
  await new Promise<void>((resolve, reject) => {
    const tx = db.transaction('pending', 'readwrite')
    tx.objectStore('pending').delete(viewerId)
    tx.oncomplete = () => resolve()
    tx.onerror = () => reject(tx.error || new Error('删除生成恢复记录失败'))
    tx.onabort = () => reject(tx.error || new Error('删除生成恢复记录已中止'))
  }).finally(() => db.close())
}
</script>

<style scoped>
:global(.video-set-editor-modal.ant-modal-wrap) { display: flex; align-items: center; padding: 16px 0; }
:global(.video-set-editor-modal .ant-modal) { top: 0; max-width: calc(100vw - 32px); margin: auto; padding-bottom: 0; }
:global(.video-set-editor-modal .ant-modal-content) { display: flex; flex-direction: column; max-height: calc(100dvh - 32px); overflow: hidden; }
:global(.video-set-editor-modal .ant-modal-header), :global(.video-set-editor-modal .ant-modal-footer) { flex: 0 0 auto; }
:global(.video-set-editor-modal .ant-modal-body) { min-height: 0; max-height: none; overflow-y: auto; overscroll-behavior: contain; }
.video-set-editor-error { position: sticky; top: 0; z-index: 2; margin-bottom: 16px; }
.video-set-editor-form { display: grid; grid-template-columns: minmax(0, 1.15fr) minmax(0, 1fr); gap: 28px; }
.video-set-editor-story, .video-set-editor-settings { min-width: 0; }
.video-set-editor-settings { padding-left: 28px; border-left: 1px solid var(--juhe-border); }
.video-set-editor-section-head { margin-bottom: 18px; }
.video-set-editor-section-head h3 { margin: 0 0 4px; color: var(--juhe-fg); font-size: 15px; font-weight: 600; }
.video-set-editor-section-head p { margin: 0; color: var(--juhe-muted); font-size: 12px; line-height: 1.5; }
.video-set-editor-form :deep(.ant-form-item) { margin-bottom: 16px; }
.video-set-editor-form :deep(.ant-form-item-extra) { color: var(--juhe-muted); font-size: 12px; line-height: 1.5; }
.video-set-editor-script :deep(textarea) { min-height: 260px; line-height: 1.7; resize: vertical; }
.video-set-editor-specs { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.video-duration-range { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.video-duration-range :deep(.ant-input-number) { width: 82px; }
@media (max-width: 768px) {
  :global(.video-set-editor-modal.ant-modal-wrap) { padding: 12px 0; }
  :global(.video-set-editor-modal .ant-modal) { margin: auto; }
  :global(.video-set-editor-modal .ant-modal-content) { max-height: calc(100dvh - 24px); }
  .video-set-editor-form { grid-template-columns: minmax(0, 1fr); gap: 8px; }
  .video-set-editor-settings { padding: 20px 0 0; border-top: 1px solid var(--juhe-border); border-left: 0; }
  .video-set-editor-script :deep(textarea) { min-height: 200px; }
}
.video-workbench, .video-composer, .video-assets-panel {
  --video-line: var(--juhe-border, #e5e7eb);
  --video-muted: var(--juhe-muted, #54606a);
}
.video-workbench-head h2 { font-size: 20px; font-weight: 650; color: var(--juhe-fg); }
.video-workbench-head { padding-bottom: 12px; border-bottom: 1px solid var(--video-line); }
.video-workbench-main { display:flex; flex-direction:column; min-width:0; min-height:0; }
.video-workbench h3 { margin: 0; font-size: 14px; font-weight: 650; }
.video-icon-actions { display: flex; align-items: center; gap: 2px; flex: 0 0 auto; }
.video-icon-button { width: 32px; min-width: 32px; height: 32px; color: var(--juhe-muted); }
.video-icon-button.ant-btn-dangerous { color: #a33c39; }
.video-icon-button:focus-visible, .video-set-item:focus-visible { outline: 2px solid var(--juhe-accent, #176869); outline-offset: -2px; }
.video-composer {
  min-width:0;
  max-height:calc(100dvh - 170px);
  overflow-y:auto;
  padding:0 4px 4px;
}
.video-assets-panel{max-height:calc(100dvh - 170px);overflow-y:auto}
.video-history{min-width:0;min-height:0;flex:1 1 auto;overflow-y:auto;margin-top:8px;padding:0 4px 6px 0}
.video-shot-heading > div{display:flex;align-items:baseline;flex-wrap:wrap;gap:8px}
.video-result-preview{
  position:relative;display:grid;place-items:center;width:100%;aspect-ratio:16 / 9;overflow:hidden;
  padding:0;border:0;border-radius:6px;background:#283639;color:#fff;font-size:25px;cursor:pointer;
}
.video-result-preview img{position:absolute;inset:0;width:100%;height:100%;object-fit:cover}
.video-result-preview > :not(img){position:relative;display:grid;place-items:center;width:42px;height:42px;background:rgba(24,32,34,.65);border-radius:50%;color:#fff}
.video-result-preview:focus-visible{outline:2px solid var(--juhe-accent);outline-offset:2px}
.video-composer :deep(.ant-form-item) { margin-bottom: 12px; }
.video-model-row, .video-extra-options, .video-optional-audio { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.video-prompt-references { display: grid; gap: 6px; margin-top: 8px; color: var(--video-muted); font-size: 12px; }
.video-prompt-references ul { display: flex; flex-wrap: wrap; gap: 6px; padding: 0; margin: 0; list-style: none; }
.video-prompt-references li { display: flex; align-items: center; gap: 4px; max-width: 100%; padding-left: 8px; border: 1px solid var(--video-line); border-radius: 6px; }
.video-prompt-references li > span { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.video-model-row :deep(.ant-form-item-explain) { font-size: 12px; color: var(--video-muted); }
.video-generate-button { font-weight: 600; }
.video-composer .video-submit-row { margin-top: 12px; flex-wrap: wrap; }
.video-composer :deep(.ant-alert) { margin-bottom: 8px; }
.video-prompt-editor { background: var(--juhe-surface, #fff); }
.video-prompt-editor:focus-visible { scroll-margin-block: 16px; }
.video-shot-heading { margin-bottom: 8px; }
.video-generation-actions { display:flex; align-items:center; flex-wrap:wrap; gap:4px; }
.video-assets-actions { flex: 1; justify-content: flex-end; }
.video-asset-row audio { display: block; width: 100%; min-width: 0; grid-column: 1 / -1; height: 32px; }
.video-asset-controls { grid-column: 1 / -1; display: flex; align-items: center; justify-content: flex-end; flex-wrap: wrap; gap: 4px; }
.video-set-item strong { display: -webkit-box; overflow: hidden; -webkit-box-orient: vertical; -webkit-line-clamp: 2; overflow-wrap: anywhere; font-weight: 600; }
.video-set-item > span:last-child { min-width: 0; }
.video-set-icon { margin-top: 3px; font-size: 15px; }
.video-workbench-head,.video-shot-heading,.video-set-sidebar-head,.video-set-settings-head{display:flex;align-items:center;gap:12px}
.video-workbench-head,.video-shot-heading,.video-set-sidebar-head{justify-content:space-between}
.video-workbench-head h2,.video-shot-heading h3{margin:0}
.video-set-settings{flex:0 0 auto;margin-bottom:8px}
.video-set-settings-head h3{font-size:17px;overflow-wrap:anywhere}
.video-set-settings-head{justify-content:space-between;flex-wrap:wrap}.video-set-settings-head p{display:-webkit-box;-webkit-box-orient:vertical;-webkit-line-clamp:2;overflow:hidden;margin:4px 0 0;color:var(--text-secondary,#667085);overflow-wrap:anywhere}
.video-workbench-hint{display:block;margin-top:6px;color:var(--video-muted);font-size:12px}
.video-set-settings .video-icon-actions{flex-wrap:wrap}
.video-storyboard-panel{max-height:calc(100dvh - 220px);overflow-y:auto;padding:0 4px 4px}
.video-storyboard-list,.video-export-list{display:grid;gap:10px;margin:12px 0}
.video-storyboard-shot,.video-export-row{padding:12px;border:1px solid var(--video-line);border-radius:8px}
.video-storyboard-shot :deep(.ant-form-item){margin-bottom:10px}
.video-storyboard-audio summary{cursor:pointer;color:var(--video-muted);padding:4px 0 8px}
.video-storyboard-prompt-preview{margin-bottom:6px;padding:8px 10px;border:1px solid var(--video-line);border-radius:6px;white-space:pre-wrap;overflow-wrap:anywhere}
.video-storyboard-token{display:inline-block;margin:0 2px;padding:0 5px;border-radius:4px;background:var(--juhe-accent-soft,#e6f4ff);color:var(--juhe-accent,#0958d9)}
.video-storyboard-references{display:grid;gap:4px;margin-top:8px;color:var(--video-muted);font-size:12px}
.video-storyboard-reference,.video-storyboard-add-reference{display:flex;align-items:center;gap:6px;margin-top:4px}
.video-storyboard-reference :deep(.ant-select),.video-storyboard-add-reference :deep(.ant-select){flex:1;min-width:0}
.video-storyboard-actions{justify-content:flex-end;flex-wrap:wrap;padding-top:12px;border-top:1px solid var(--video-line)}
.video-export-row{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
.video-export-row span{color:var(--video-muted)}
.video-workbench-head p,.video-shot-heading span{color:var(--text-secondary,#667085)}
.video-prompt-editor{min-height:156px;padding:12px 14px;border:1px solid var(--video-line);border-radius:8px;line-height:1.65;white-space:pre-wrap;overflow-wrap:anywhere;outline:none}
.video-prompt-shell{position:relative}
.video-prompt-editor:focus{border-color:var(--color-primary,#1677ff);box-shadow:0 0 0 2px rgba(22,119,255,.12)}
.video-prompt-editor:empty::before{content:attr(data-placeholder);color:#98a2b3;pointer-events:none}
.video-prompt-editor :deep(.video-prompt-asset-token){display:inline-block;max-width:100%;margin:0 2px;padding:0 5px;border:1px solid var(--video-line);border-radius:4px;background:var(--juhe-accent-soft,#e6f4ff);color:var(--juhe-accent,#0958d9);overflow-wrap:anywhere}
.video-prompt-meta{display:flex;gap:12px;margin-top:6px;color:var(--text-secondary,#667085);font-size:12px}
.video-asset-candidate-menu{position:absolute;z-index:5;left:0;right:0;top:100%;display:grid;gap:2px;max-height:220px;overflow:auto;padding:5px;border:1px solid var(--border-color,#d9d9d9);border-radius:6px;background:#fff;box-shadow:0 6px 16px rgba(0,0,0,.12)}
.video-asset-candidate-menu button{display:flex;align-items:center;gap:8px;padding:6px 8px;border:0;border-radius:4px;background:transparent;color:inherit;cursor:pointer;text-align:left}.video-asset-candidate-menu button:hover{background:#f5f5f5}.video-asset-candidate-menu img{width:28px;height:28px;object-fit:cover;border-radius:3px}.video-candidate-empty{padding:8px;color:var(--text-secondary,#667085);font-size:12px}
.video-warning,.video-missing-assets{color:#b42318}
.video-missing-assets{display:grid;gap:6px;margin-top:8px;font-size:12px}
.video-missing-assets>div{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
.video-submit-row,.video-assets-actions{display:flex;align-items:center;gap:8px}
.video-input-conflict{display:flex;align-items:center;gap:4px 12px;flex-wrap:wrap;margin:8px 0;padding:8px 10px;border:1px solid #fecdca;border-radius:6px;background:#fef3f2;color:#b42318}
.video-assets-head{display:flex;align-items:flex-start;justify-content:space-between;gap:16px}
.video-asset-file-field{display:flex;align-items:center;gap:12px;min-width:0;padding:10px 12px;border:1px dashed var(--video-line, var(--juhe-border, #e5e7eb));border-radius:8px;background:var(--juhe-surface-soft,#f7f8fa)}
.video-asset-file-icon{display:grid;place-items:center;flex:0 0 auto;width:36px;height:36px;border-radius:8px;background:var(--juhe-accent-soft,#e6f4ff);color:var(--juhe-accent,#0958d9);font-size:18px}
.video-asset-file-meta{display:grid;flex:1 1 auto;min-width:0;gap:2px}
.video-asset-file-meta strong{min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-weight:600;color:var(--juhe-fg)}
.video-asset-file-meta small{min-width:0;overflow-wrap:anywhere;color:var(--juhe-muted);font-size:12px;line-height:1.5}
.video-asset-file-action{flex:0 0 auto}
.video-assets-list{display:grid;gap:8px;margin-top:14px}
.video-asset-row{display:grid;grid-template-columns:48px minmax(0,1fr);align-items:center;gap:8px;min-width:0;padding:9px;background:var(--juhe-surface-soft,#f7f8fa);border:1px solid var(--video-line);border-radius:8px}
.video-asset-row img{width:48px;height:48px;object-fit:cover;border-radius:4px;background:#f2f4f7}.video-asset-row.is-video{grid-template-columns:120px minmax(0,1fr)}.video-asset-video{width:120px;height:68px;object-fit:cover;border-radius:4px;background:#000}.video-asset-info{display:grid;min-width:0;flex:1}.video-asset-info strong,.video-asset-info small{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.video-asset-info small{color:var(--text-secondary,#667085)}
.video-audio-icon{display:grid;place-items:center;width:48px;height:48px;border-radius:4px;background:var(--juhe-accent-soft,#f4f4f5);color:var(--juhe-accent,#3f6212);font-size:18px}
.video-recovery-alert{margin-bottom:16px}.video-recovery-actions{margin-top:8px}
.video-workbench-head,.video-page-error,.video-recovery-alert{flex-shrink:0}
.video-workbench-layout{
  display:grid;
  flex:1 1 auto;
  min-height:0;
  grid-template-columns:190px minmax(0,1fr);
  grid-template-rows:minmax(0,1fr);
  gap:20px;
  margin-top:16px;
}
.video-set-sidebar{overflow-y:auto}
.video-set-sidebar{border-right:1px solid var(--border-color,#e5e7eb);padding-right:16px}
.video-set-item{display:flex;width:100%;align-items:flex-start;gap:8px;margin-top:6px;padding:9px;border:0;border-radius:6px;background:transparent;color:inherit;cursor:pointer;text-align:left}
.video-set-item:hover{background:var(--juhe-surface-soft,#f5f6f7)}
.video-set-item small{color:var(--text-secondary,#667085)}
.video-set-item.is-active{background:var(--juhe-accent-soft,#e6f4ff);color:var(--juhe-accent,#1677ff)}
.video-params{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:12px}
.video-shots{display:grid;gap:10px}
.video-shot{border:1px solid var(--video-line);border-radius:8px;padding:12px 14px}
.video-demo-badge{display:inline-flex;align-items:center;padding:2px 7px;border-radius:999px;background:#e9f6f1;color:#176869;font-size:11px}
.video-shot-top{display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:6px}
.video-shot-top .video-submit-row{gap:2px;flex-wrap:wrap}
.video-shot-top .video-shot-generate:not(:disabled){color:var(--juhe-accent);background:var(--juhe-accent-soft)}
.video-shot-top > strong{min-width:0;overflow-wrap:anywhere}
.video-shot-content{display:grid;align-items:center;grid-template-columns:minmax(0,1fr);gap:12px}
.video-shot-content:has(> .video-result-preview){grid-template-columns:minmax(140px,220px) minmax(0,1fr)}
.video-shot{display:grid;grid-template-columns:minmax(180px,280px) minmax(0,1fr);grid-template-rows:auto 1fr;gap:0 18px}
.video-shot > .video-shot-top{grid-column:2;grid-row:1}
.video-shot > .video-shot-content{display:contents}
.video-shot .video-result-preview,.video-shot-placeholder{grid-column:1;grid-row:1 / 3}
.video-shot-placeholder{display:grid;place-items:center;align-self:stretch;width:100%;min-width:0;min-height:100px;aspect-ratio:16 / 9;border-radius:6px;background:var(--fill-quaternary,#f3f5f5);color:var(--text-tertiary,#98a2a3);font-size:24px}
.video-shot .video-shot-info{grid-column:2;grid-row:2;align-content:start}
.video-shot-info{display:grid;gap:6px;min-width:0}
.video-shot-status-row{display:flex;align-items:center;flex-wrap:wrap;gap:8px;color:var(--text-secondary,#667085);font-size:12px}
.video-shot-spec{min-width:0;overflow-wrap:anywhere}
.video-draft-status{padding:3px 8px;border-radius:999px;background:var(--juhe-accent-soft);color:var(--juhe-fg-soft);font-weight:600}
.video-draft-status.is-submitting,.video-draft-status.is-queued,.video-draft-status.is-running{background:var(--juhe-warn-soft);color:var(--juhe-fg-soft)}
.video-draft-status.is-completed{background:var(--juhe-ok-soft);color:var(--juhe-fg-soft)}
.video-draft-status.is-submission_unknown{background:var(--juhe-danger-soft);color:var(--juhe-danger)}
.video-draft-status.is-abandoned{background:var(--juhe-surface-soft);color:var(--juhe-muted)}
.video-regenerate-prompt{display:-webkit-box;overflow:hidden;-webkit-box-orient:vertical;-webkit-line-clamp:3;white-space:pre-wrap;overflow-wrap:anywhere;line-height:1.6}
.video-regenerate-assets{display:grid;gap:4px}
.video-regenerate-alert{margin-top:12px}
.video-shot-draft-summary{display:flex;flex-direction:column;gap:6px;min-width:0}
.video-shot-script,.video-shot-prompt{
  display:-webkit-box;overflow:hidden;-webkit-box-orient:vertical;
  margin:0;white-space:pre-wrap;overflow-wrap:anywhere;color:var(--text-secondary,#667085);line-height:1.6
}
.video-shot-script{-webkit-line-clamp:2}
.video-completed-script{max-width:64ch;margin-top:4px}
.video-shot-prompt{-webkit-line-clamp:3}
.video-shot-script strong,.video-shot-prompt strong{margin-inline-end:8px;color:var(--text-primary,#1d2939);font-size:12px}
.video-shot-audio{display:flex;flex-wrap:wrap;gap:4px 12px;color:var(--video-muted);font-size:12px}
.video-simulation-note,.video-composer-note{color:var(--text-secondary,#667085);font-size:12px}
.video-demo-preview{background:linear-gradient(135deg,#173c3d,#274c4b)}
.video-storyboard-source{margin:10px 0;padding:8px 10px;border:1px solid var(--video-line);border-radius:6px;color:var(--text-secondary,#667085);font-size:12px}
.video-storyboard-source p{max-height:140px;overflow:auto;margin:8px 0 0;white-space:pre-wrap;line-height:1.6}
.video-preview{display:block;width:100%;max-height:65vh;margin-bottom:16px;background:#111827}
:global(.video-workbench .ant-alert),:global(.video-storyboard-panel .ant-alert),:global(.video-composer .ant-alert),:global(.video-assets-panel .ant-alert),:global(.video-asset-editor-error),:global(.video-set-editor-error),:global(.video-regenerate-alert){display:flex !important}
@media(max-width:900px){
  .video-workbench-layout{
    grid-template-columns:minmax(0,1fr);
    grid-template-rows:auto minmax(0,1fr);
    gap:10px;
  }
  .video-set-sidebar,.video-workbench-main{overflow:visible}
  .video-set-sidebar{border-right:0;border-bottom:1px solid var(--video-line);padding:0 0 12px}
  .video-set-list{display:flex;gap:6px;overflow-x:auto;padding:0 0 4px}
  .video-set-item{width:auto;min-width:136px;max-width:190px;flex:0 0 auto}
  .video-set-item strong{overflow:hidden;display:-webkit-box;-webkit-box-orient:vertical;-webkit-line-clamp:2}
  .video-set-settings-head{flex-wrap:wrap}
  .video-set-settings-head > div:first-child{min-width:0}
  .video-model-row{grid-template-columns:minmax(0,1fr);gap:0}
  .video-icon-button{width:36px;min-width:36px;height:36px}
}
@media(max-width:640px){
  .video-shot{grid-template-columns:minmax(0,1fr)}
  .video-shot > .video-shot-top,.video-shot .video-result-preview,.video-shot-placeholder,.video-shot .video-shot-info{grid-column:1;grid-row:auto}
  .video-shot .video-result-preview,.video-shot-placeholder{max-width:380px;width:100%;margin:4px 0 10px}
}
</style>
