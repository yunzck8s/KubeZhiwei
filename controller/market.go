package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

var (
	maxMarketSingleUploadBytes    int64 = 512 << 20              // 512 MiB
	maxMarketChunkPartUploadBytes int64 = (128 << 20) + (4 << 20) // 128 MiB part + multipart envelope
	maxMarketJSONBodyBytes        int64 = 4 << 20                // 4 MiB JSON body limit
)

var Market marketAPI

type marketAPI struct{}

func respondMarketError(ctx *gin.Context, err error) {
	status := http.StatusInternalServerError
	var maxErr *http.MaxBytesError
	switch {
	case errors.As(err, &maxErr):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, service.ErrMarketNotReady):
		status = http.StatusServiceUnavailable
	case errors.Is(err, service.ErrBadRequest):
		status = http.StatusBadRequest
	case errors.Is(err, service.ErrMarketForbidden), errors.Is(err, service.ErrCRDForbidden), errors.Is(err, service.ErrApplyForbidden):
		status = http.StatusForbidden
	case errors.Is(err, service.ErrMarketNotFound), errors.Is(err, service.ErrHelmReleaseNotFound), errors.Is(err, service.ErrWorkloadNotFound):
		status = http.StatusNotFound
	case errors.Is(err, service.ErrMarketConflict):
		status = http.StatusConflict
	case errors.Is(err, service.ErrMarketArtifactEvicted):
		status = http.StatusGone
	case errors.Is(err, service.ErrMarketBusy):
		status = http.StatusTooManyRequests
		ctx.Header("Retry-After", "1")
	}
	ctx.JSON(status, gin.H{"msg": err.Error(), "data": nil})
}

func requireAuthenticatedPrincipal(ctx *gin.Context) (*store.Principal, bool) {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		if rt := service.GetHARuntime(); rt != nil && rt.IAM != nil {
			RespondForbidden(ctx, "未认证主体禁止访问")
			return nil, false
		}
	}
	return p, true
}

func bindMarketJSON(ctx *gin.Context, dst any, optional bool) bool {
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxMarketJSONBodyBytes)
	err := ctx.ShouldBindJSON(dst)
	if err == nil {
		return true
	}
	if optional && errors.Is(err, io.EOF) {
		return true
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) || strings.Contains(err.Error(), "request body too large") {
		ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
		return false
	}
	ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("参数解析失败: %v", err), "data": nil})
	return false
}

func marketActorInfo(ctx *gin.Context) (userID, actor string) {
	uid, name := middle.PrincipalActor(ctx)
	if name == "" {
		name = "admin"
	}
	return uid, name
}

// GetStatus GET /api/market/status
func (m *marketAPI) GetStatus(ctx *gin.Context) {
	st := service.GetMarketService().GetStatus(ctx.Request.Context())
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取应用市场状态成功", "data": st})
}

// ListApps GET /api/market/apps
func (m *marketAPI) ListApps(ctx *gin.Context) {
	items, total, err := service.GetMarketService().ListApps(
		ctx.Request.Context(),
		ctx.Query("keyword"),
		ctx.Query("category"),
		ctx.Query("app_type"),
	)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取应用市场列表成功", "data": gin.H{"items": items, "total": total}})
}

// GetAppDetail GET /api/market/apps/:appId
func (m *marketAPI) GetAppDetail(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	detail, err := service.GetMarketService().GetAppDetailScoped(
		ctx.Request.Context(),
		ctx.Param("appId"),
		ctx.Query("cluster"),
		ctx.Query("namespace"),
		p,
	)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取应用详情成功", "data": detail})
}

// DeleteApp DELETE /api/market/apps/:appId
func (m *marketAPI) DeleteApp(ctx *gin.Context) {
	force := strings.EqualFold(ctx.Query("force"), "true") || ctx.Query("force") == "1"
	if err := service.GetMarketService().DeleteApp(ctx.Request.Context(), ctx.Param("appId"), force); err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除应用成功", "data": gin.H{"deleted": true}})
}

// GetChartDetail GET /api/market/apps/:appId/charts/:version
func (m *marketAPI) GetChartDetail(ctx *gin.Context) {
	detail, err := service.GetMarketService().GetChartDetailWithVariant(
		ctx.Request.Context(),
		ctx.Param("appId"),
		ctx.Param("version"),
		ctx.Query("variant"),
	)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 Chart 版本详情成功", "data": detail})
}

// UpdateChartStatus PUT /api/market/apps/:appId/charts/:version/status
func (m *marketAPI) UpdateChartStatus(ctx *gin.Context) {
	var body struct {
		Status  string `json:"status"`
		Variant string `json:"variant"`
	}
	if !bindMarketJSON(ctx, &body, false) {
		return
	}
	variant := FirstNonEmptyTrimmed(body.Variant, ctx.Query("variant"))
	cv, err := service.GetMarketService().UpdateChartStatusWithVariant(
		ctx.Request.Context(),
		ctx.Param("appId"),
		ctx.Param("version"),
		variant,
		body.Status,
	)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新 Chart 状态成功", "data": cv})
}

// DeleteChartVersion DELETE /api/market/apps/:appId/charts/:version
func (m *marketAPI) DeleteChartVersion(ctx *gin.Context) {
	res, err := service.GetMarketService().DeleteChartVersion(
		ctx.Request.Context(),
		ctx.Param("appId"),
		ctx.Param("version"),
		ctx.Query("variant"),
	)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除 Chart 版本成功", "data": res})
}

// ListAppImages GET /api/market/apps/:appId/images
func (m *marketAPI) ListAppImages(ctx *gin.Context) {
	items, err := service.GetMarketService().ListAppImages(ctx.Request.Context(), ctx.Param("appId"))
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取镜像列表成功", "data": gin.H{"items": items, "total": len(items)}})
}

// SyncAppImagesAll POST /api/market/apps/:appId/images/sync-all
func (m *marketAPI) SyncAppImagesAll(ctx *gin.Context) {
	var body service.MarketSyncAllImagesRequest
	if !bindMarketJSON(ctx, &body, true) {
		return
	}
	res, err := service.GetMarketService().SyncAppImagesAll(ctx.Request.Context(), ctx.Param("appId"), body)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "批量镜像推送同步完成", "data": res})
}

// SyncImage POST /api/market/images/:imageId/sync
func (m *marketAPI) SyncImage(ctx *gin.Context) {
	var body struct {
		Cluster string `json:"cluster"`
	}
	if !bindMarketJSON(ctx, &body, true) {
		return
	}
	rec, err := service.GetMarketService().SyncImageByID(ctx.Request.Context(), ctx.Param("imageId"), body.Cluster)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "镜像推送同步完成", "data": rec})
}

// SetImagePin PUT /api/market/images/:imageId/pin
func (m *marketAPI) SetImagePin(ctx *gin.Context) {
	var body struct {
		Pinned bool `json:"pinned"`
	}
	if !bindMarketJSON(ctx, &body, false) {
		return
	}
	_, actor := marketActorInfo(ctx)
	res, err := service.GetMarketService().SetMarketImagePin(ctx.Request.Context(), ctx.Param("imageId"), body.Pinned, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新镜像归档保护状态成功", "data": res})
}

// GetStorageSettings GET /api/market/settings/storage
func (m *marketAPI) GetStorageSettings(ctx *gin.Context) {
	ov, err := service.GetMarketService().GetMarketStorageOverview(ctx.Request.Context())
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取应用市场存储概览成功", "data": ov})
}

// UpdateStorageSettings PUT /api/market/settings/storage
func (m *marketAPI) UpdateStorageSettings(ctx *gin.Context) {
	var req service.MarketStorageSettingsUpdateRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	_, actor := marketActorInfo(ctx)
	svc := service.GetMarketService()
	if _, err := svc.UpdateMarketStorageSettings(ctx.Request.Context(), req, actor); err != nil {
		respondMarketError(ctx, err)
		return
	}
	ov, err := svc.GetMarketStorageOverview(ctx.Request.Context())
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新应用市场存储策略成功", "data": ov})
}

// RunStorageCleanup POST /api/market/settings/storage/cleanup
func (m *marketAPI) RunStorageCleanup(ctx *gin.Context) {
	var req service.MarketStorageGCRequest
	if !bindMarketJSON(ctx, &req, true) {
		return
	}
	_, actor := marketActorInfo(ctx)
	res, err := service.GetMarketService().RunMarketStorageGC(ctx.Request.Context(), req, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "执行应用市场存储清理成功", "data": res})
}

// GetClusterEnvHints GET /api/market/clusters/env-hints
func (m *marketAPI) GetClusterEnvHints(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	cluster := ctx.Query("cluster")
	normCluster := NormalizeClusterForRBAC(cluster)
	if p != nil && !p.IsSuperAdmin && !p.Breakglass {
		hasClusterVis := service.PrincipalHasClusterPerm(p, normCluster, "cluster.read") ||
			service.PrincipalHasClusterPerm(p, normCluster, "cluster.node.read") ||
			service.PrincipalAllNamespacesAllowed(p, normCluster, "helm.read") ||
			service.PrincipalAllNamespacesAllowed(p, normCluster, "helm.write") ||
			len(service.PrincipalAllowedNamespacesAnyPerm(p, normCluster, "helm.read", "helm.write")) > 0
		if !hasClusterVis {
			RespondForbidden(ctx, "当前用户无权查看目标集群环境信息")
			return
		}
	}
	hints, err := service.GetMarketService().GetClusterEnvHints(ctx.Request.Context(), cluster)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取集群环境提示成功", "data": hints})
}

func saveMultipartFileToTemp(fh *multipart.FileHeader, prefix string) (path string, size int64, shaHex string, err error) {
	src, err := fh.Open()
	if err != nil {
		return "", 0, "", err
	}
	defer src.Close()
	tmp, err := os.CreateTemp("", prefix+"-*"+filepath.Ext(fh.Filename))
	if err != nil {
		return "", 0, "", err
	}
	tmpPath := tmp.Name()
	h := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, h), src)
	closeErr := tmp.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return "", 0, "", copyErr
		}
		return "", 0, "", closeErr
	}
	return tmpPath, written, hex.EncodeToString(h.Sum(nil)), nil
}

// UploadPackage POST /api/market/packages/upload
func (m *marketAPI) UploadPackage(ctx *gin.Context) {
	svc := service.GetMarketService()
	if err := svc.CheckReady(); err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxMarketSingleUploadBytes)
	if err := ctx.Request.ParseMultipartForm(8 << 20); err != nil {
		if ctx.Request.MultipartForm != nil {
			_ = ctx.Request.MultipartForm.RemoveAll()
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) || strings.Contains(err.Error(), "request body too large") {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "离线包超出单次直传限制，请改用分片上传链路", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("解析 Multipart 上传表单失败: %v", err), "data": nil})
		return
	}
	defer func() {
		if ctx.Request.MultipartForm != nil {
			_ = ctx.Request.MultipartForm.RemoveAll()
		}
	}()

	meta := service.MarketUploadMetadata{
		AppID:        ctx.PostForm("app_id"),
		AppSlug:      ctx.PostForm("app_slug"),
		DisplayName:  ctx.PostForm("display_name"),
		Category:     ctx.PostForm("category"),
		AppType:      ctx.PostForm("app_type"),
		RuntimeType:  ctx.PostForm("runtime_type"),
		Variant:      ctx.PostForm("variant"),
		BundleVer:    ctx.PostForm("bundle_version"),
		ChartPath:    ctx.PostForm("chart_path"),
		Changelog:    ctx.PostForm("changelog"),
		SourceSystem: FirstNonEmptyTrimmed(ctx.PostForm("source_system"), "web_ui"),
		SHA256:       ctx.PostForm("sha256"),
		DryRun:       strings.EqualFold(ctx.PostForm("dry_run"), "true") || ctx.PostForm("dry_run") == "1",
	}

	var tempFiles []string
	defer func() {
		for _, p := range tempFiles {
			_ = os.Remove(p)
		}
	}()

	var archivePath, archiveName, archiveSHA, chartPath string
	var archiveSize int64
	var imagePaths []string

	if fileHdr, ferr := ctx.FormFile("file"); ferr == nil && fileHdr != nil {
		p, sz, sha, serr := saveMultipartFileToTemp(fileHdr, "kubea-upload")
		if serr != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("保存上传文件失败: %v", serr), "data": nil})
			return
		}
		tempFiles = append(tempFiles, p)
		archivePath, archiveName, archiveSize, archiveSHA = p, fileHdr.Filename, sz, sha
	} else {
		if chartHdr, cerr := ctx.FormFile("chart"); cerr == nil && chartHdr != nil {
			p, _, _, serr := saveMultipartFileToTemp(chartHdr, "kubea-chart")
			if serr != nil {
				ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("保存 Chart 文件失败: %v", serr), "data": nil})
				return
			}
			tempFiles = append(tempFiles, p)
			chartPath = p
		}
		if ctx.Request.MultipartForm != nil {
			for _, ih := range ctx.Request.MultipartForm.File["images"] {
				p, _, _, serr := saveMultipartFileToTemp(ih, "kubea-img")
				if serr != nil {
					ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("保存镜像文件失败: %v", serr), "data": nil})
					return
				}
				tempFiles = append(tempFiles, p)
				imagePaths = append(imagePaths, p)
			}
		}
	}

	if archivePath == "" && chartPath == "" && len(imagePaths) == 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请提供 file 离线包或 chart/images 文件", "data": nil})
		return
	}

	_, actor := marketActorInfo(ctx)
	res, err := svc.ProcessUploadedArchive(ctx.Request.Context(), archivePath, archiveName, archiveSize, archiveSHA, "", chartPath, imagePaths, meta, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	msg := "离线包上传并解析成功"
	if res.AlreadyExists {
		msg = "幂等命中已有离线包版本"
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": msg, "data": res})
}

// InitChunkUpload POST /api/market/packages/uploads/init
func (m *marketAPI) InitChunkUpload(ctx *gin.Context) {
	var req service.MarketChunkInitRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	_, actor := marketActorInfo(ctx)
	sess, err := service.GetMarketService().InitChunkedUpload(ctx.Request.Context(), req, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	expStr := ""
	if sess.ExpiresAt != nil {
		expStr = sess.ExpiresAt.UTC().Format(time.RFC3339)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "初始化分片上传会话成功",
		"data": gin.H{
			"upload_id":      sess.ID,
			"file_name":      sess.FileName,
			"file_size":      sess.TotalSize,
			"part_size":      sess.ChunkSize,
			"total_parts":    sess.TotalParts,
			"uploaded_parts": sess.UploadedParts,
			"status":         "uploading",
			"expires_at":     expStr,
		},
	})
}

// UploadChunkPart PUT /api/market/packages/uploads/:uploadId/parts/:partNum
func (m *marketAPI) UploadChunkPart(ctx *gin.Context) {
	uploadID := ctx.Param("uploadId")
	partNum, err := strconv.Atoi(ctx.Param("partNum"))
	if err != nil || partNum < 1 {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "partNum 必须为 >= 1 的整数", "data": nil})
		return
	}

	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxMarketChunkPartUploadBytes)
	defer ctx.Request.Body.Close()

	var reader io.Reader = ctx.Request.Body
	size := ctx.Request.ContentLength
	ct := strings.ToLower(strings.TrimSpace(ctx.GetHeader("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if perr := ctx.Request.ParseMultipartForm(4 << 20); perr != nil {
			if ctx.Request.MultipartForm != nil {
				_ = ctx.Request.MultipartForm.RemoveAll()
			}
			var maxErr *http.MaxBytesError
			if errors.As(perr, &maxErr) || strings.Contains(perr.Error(), "request body too large") {
				ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "单个分片超出最大上传限制", "data": nil})
				return
			}
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("解析分片 Multipart 表单失败: %v", perr), "data": nil})
			return
		}
		defer func() {
			if ctx.Request.MultipartForm != nil {
				_ = ctx.Request.MultipartForm.RemoveAll()
			}
		}()
		fh, ferr := ctx.FormFile("file")
		if ferr != nil || fh == nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "multipart 分片上传缺少 file 字段", "data": nil})
			return
		}
		f, oerr := fh.Open()
		if oerr != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": oerr.Error(), "data": nil})
			return
		}
		defer f.Close()
		reader = f
		size = fh.Size
	}

	info, err := service.GetMarketService().UploadChunkPart(ctx.Request.Context(), uploadID, partNum, reader, size)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "分片上传成功",
		"data": gin.H{
			"upload_id":  uploadID,
			"part_num":   info.PartNumber,
			"size":       info.Size,
			"size_bytes": info.Size,
			"etag":       info.ETag,
		},
	})
}

// GetChunkUploadSession GET /api/market/packages/uploads/:uploadId
func (m *marketAPI) GetChunkUploadSession(ctx *gin.Context) {
	sess, err := service.GetMarketService().GetChunkedUploadSession(ctx.Request.Context(), ctx.Param("uploadId"))
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	expStr := ""
	if sess.ExpiresAt != nil {
		expStr = sess.ExpiresAt.UTC().Format(time.RFC3339)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "获取分片上传会话成功",
		"data": gin.H{
			"upload_id":      sess.ID,
			"bundle_id":      sess.BundleID,
			"file_name":      sess.FileName,
			"file_size":      sess.TotalSize,
			"part_size":      sess.ChunkSize,
			"total_parts":    sess.TotalParts,
			"uploaded_parts": sess.UploadedParts,
			"uploaded_bytes": sess.UploadedBytes,
			"status":         sess.Status,
			"error_text":     sess.ErrorText,
			"expires_at":     expStr,
		},
	})
}

// CompleteChunkUpload POST /api/market/packages/uploads/:uploadId/complete
func (m *marketAPI) CompleteChunkUpload(ctx *gin.Context) {
	var body struct {
		SHA256 string                         `json:"sha256"`
		DryRun bool                           `json:"dry_run"`
		Async  *bool                          `json:"async"`
		Parts  []service.MarketChunkPartCheck `json:"parts"`
	}
	if !bindMarketJSON(ctx, &body, true) {
		return
	}
	_, actor := marketActorInfo(ctx)
	res, accepted, err := service.GetMarketService().CompleteChunkedUploadWithAsync(
		ctx.Request.Context(), ctx.Param("uploadId"), body.SHA256, body.DryRun, body.Async, body.Parts, actor,
	)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	if accepted {
		ctx.JSON(http.StatusAccepted, gin.H{"msg": "离线包分片已合并，正在后台异步解析", "data": res})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "离线包分片合并与解析成功", "data": res})
}

// AbortChunkUpload DELETE /api/market/packages/uploads/:uploadId
func (m *marketAPI) AbortChunkUpload(ctx *gin.Context) {
	uploadID := ctx.Param("uploadId")
	if err := service.GetMarketService().AbortChunkedUpload(ctx.Request.Context(), uploadID); err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已取消分片上传", "data": gin.H{"upload_id": uploadID, "aborted": true}})
}

// GetBundleDetail GET /api/market/packages/:bundleId
func (m *marketAPI) GetBundleDetail(ctx *gin.Context) {
	res, err := service.GetMarketService().GetBundleDetail(ctx.Request.Context(), ctx.Param("bundleId"))
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取离线包详情成功", "data": res})
}

// GetClusterRegistry GET /api/market/registries
func (m *marketAPI) GetClusterRegistry(ctx *gin.Context) {
	svc := service.GetMarketService()
	if err := svc.CheckReady(); err != nil {
		respondMarketError(ctx, err)
		return
	}
	reg, err := svc.RegSvc().ResolveRegistry(ctx.Request.Context(), ctx.Query("cluster"))
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取集群镜像仓库配置成功", "data": reg.ClusterRegistryView})
}

// UpdateClusterRegistry PUT /api/market/registries
func (m *marketAPI) UpdateClusterRegistry(ctx *gin.Context) {
	svc := service.GetMarketService()
	if err := svc.CheckReady(); err != nil {
		respondMarketError(ctx, err)
		return
	}
	var req service.ClusterRegistryInput
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	view, err := svc.RegSvc().UpsertRegistry(ctx.Request.Context(), req)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "保存集群镜像仓库配置成功", "data": view})
}

// TestClusterRegistry POST /api/market/registries/test
func (m *marketAPI) TestClusterRegistry(ctx *gin.Context) {
	svc := service.GetMarketService()
	if err := svc.CheckReady(); err != nil {
		respondMarketError(ctx, err)
		return
	}
	var req service.ClusterRegistryInput
	if !bindMarketJSON(ctx, &req, true) {
		return
	}
	res, err := svc.RegSvc().TestRegistryConnection(ctx.Request.Context(), &req)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "镜像仓库连通性测试完成", "data": res})
}

// ListReleases GET /api/market/releases
func (m *marketAPI) ListReleases(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	cluster, ns, appID := ctx.Query("cluster"), ctx.Query("namespace"), ctx.Query("app_id")
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, cluster, ns, "helm.read")
	if !ok {
		return
	}
	items, adoptable, err := service.GetMarketService().ListMarketReleases(ctx.Request.Context(), cluster, ns, appID)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	if p != nil && !p.IsSuperAdmin && !p.Breakglass {
		allowSet := NamespaceListSet(allowed)
		filteredItems := make([]service.MarketReleaseItem, 0, len(items))
		for _, it := range items {
			if (!restrict || allowSet[it.Namespace]) && service.PrincipalHasNamespacePerm(p, it.Cluster, it.Namespace, "helm.read") {
				filteredItems = append(filteredItems, it)
			}
		}
		filteredAdopt := make([]service.AdoptableHelmRelease, 0, len(adoptable))
		for _, ad := range adoptable {
			if (!restrict || allowSet[ad.Namespace]) && service.PrincipalHasNamespacePerm(p, ad.Cluster, ad.Namespace, "helm.read") {
				filteredAdopt = append(filteredAdopt, ad)
			}
		}
		items, adoptable = filteredItems, filteredAdopt
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取应用市场部署实例成功", "data": gin.H{"items": items, "adoptable": adoptable, "total": len(items)}})
}

// AdoptRelease POST /api/market/releases/adopt
func (m *marketAPI) AdoptRelease(ctx *gin.Context) {
	if _, ok := requireAuthenticatedPrincipal(ctx); !ok {
		return
	}
	var req struct {
		Cluster     string `json:"cluster"`
		Namespace   string `json:"namespace"`
		ReleaseName string `json:"release_name"`
		AppID       string `json:"app_id"`
	}
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	if !RequireNamespacePerm(ctx, req.Cluster, req.Namespace, "helm.write") {
		return
	}
	_, actor := marketActorInfo(ctx)
	item, err := service.GetMarketService().AdoptRelease(ctx.Request.Context(), req.Cluster, req.Namespace, req.ReleaseName, req.AppID, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "纳管 Helm Release 成功", "data": item})
}

// PreviewRelease POST /api/market/releases/preview
func (m *marketAPI) PreviewRelease(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.MarketPreviewRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	if !RequireNamespacePerm(ctx, req.Cluster, req.Namespace, "helm.write") {
		return
	}
	req.Principal = p
	res, err := service.GetMarketService().PreviewRelease(ctx.Request.Context(), req)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "生成发布变更预览成功", "data": res})
}

func (m *marketAPI) handleDeployMode(ctx *gin.Context, mode, successMsg string) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.MarketDeployRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	if !RequireNamespacePerm(ctx, req.Cluster, req.Namespace, "helm.write") {
		return
	}
	req.Principal = p
	uid, actor := marketActorInfo(ctx)
	task, err := service.GetMarketService().StartDeployTask(ctx.Request.Context(), mode, req, uid, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": successMsg, "data": gin.H{"task_id": task.ID, "status": task.Status}})
}

func (m *marketAPI) InstallRelease(ctx *gin.Context) {
	m.handleDeployMode(ctx, "install", "已提交安装任务")
}
func (m *marketAPI) UpgradeImage(ctx *gin.Context) {
	m.handleDeployMode(ctx, "upgrade_image", "已提交镜像升级任务")
}
func (m *marketAPI) UpgradeChart(ctx *gin.Context) {
	m.handleDeployMode(ctx, "upgrade_chart", "已提交 Chart 升级任务")
}
func (m *marketAPI) PatchValues(ctx *gin.Context) {
	m.handleDeployMode(ctx, "patch_values", "已提交配置补丁任务")
}

// ListTasks GET /api/market/tasks
func (m *marketAPI) ListTasks(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	cluster, ns, relName := ctx.Query("cluster"), ctx.Query("namespace"), ctx.Query("release_name")
	if _, _, ok := ResolveAllowedNamespaces(ctx, cluster, ns, "helm.read"); !ok {
		return
	}
	limit, _ := strconv.Atoi(ctx.Query("limit"))
	items, err := service.GetMarketService().ListTasksScoped(ctx.Request.Context(), cluster, ns, relName, limit, p, true)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取发布任务列表成功", "data": gin.H{"items": items, "total": len(items)}})
}

// GetTask GET /api/market/tasks/:taskId
func (m *marketAPI) GetTask(ctx *gin.Context) {
	if _, ok := requireAuthenticatedPrincipal(ctx); !ok {
		return
	}
	task, err := service.GetMarketService().GetTask(ctx.Request.Context(), ctx.Param("taskId"))
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	if !RequireNamespacePerm(ctx, task.Cluster, task.Namespace, "helm.read") {
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取发布任务详情成功", "data": task})
}
