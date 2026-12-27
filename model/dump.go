package model

import "time"

// DumpType dump类型
type DumpType string

const (
	DumpTypeAuto   DumpType = "auto"   // 自动触发（OOM时）
	DumpTypeManual DumpType = "manual" // 手动触发
)

// DumpStatus dump状态
type DumpStatus string

const (
	DumpStatusPending   DumpStatus = "pending"   // 等待处理
	DumpStatusDumping   DumpStatus = "dumping"   // 正在生成dump
	DumpStatusUploading DumpStatus = "uploading" // 正在上传
	DumpStatusCompleted DumpStatus = "completed" // 已完成
	DumpStatusFailed    DumpStatus = "failed"    // 失败
)

// DumpRecord dump记录
type DumpRecord struct {
	ID            string     `json:"id"`             // 唯一ID
	Namespace     string     `json:"namespace"`      // 命名空间
	PodName       string     `json:"pod_name"`       // Pod名称
	PodUID        string     `json:"pod_uid,omitempty"`
	ContainerName string     `json:"container_name"` // 容器名称
	ServiceName   string     `json:"service_name"`   // 服务名称
	NodeName      string     `json:"node_name"`      // 节点名称
	DumpType      DumpType   `json:"dump_type"`      // dump类型
	Status        DumpStatus `json:"status"`         // 状态
	FileName      string     `json:"file_name"`      // 文件名
	ObjectName    string     `json:"object_name"`    // MinIO对象名
	FileSize      int64      `json:"file_size"`      // 文件大小（字节）
	DownloadURL   string     `json:"download_url"`   // 下载URL
	ErrorMessage  string     `json:"error_message"`  // 错误信息
	OccurredAt    time.Time  `json:"occurred_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`     // 创建时间
	CompletedAt   *time.Time `json:"completed_at"`   // 完成时间
	Cluster       string     `json:"cluster"`        // 集群名称
}

// TriggerDumpRequest 手动触发dump请求
type TriggerDumpRequest struct {
	Cluster       string    `json:"cluster"`                      // 集群名称（已废弃：平台只服务单集群，传任意值都会被归一化）
	Namespace     string    `json:"namespace" binding:"required"` // 命名空间
	PodName       string    `json:"pod_name" binding:"required"`  // Pod名称
	ContainerName string    `json:"container_name"`               // 容器名称（可选，默认第一个容器）
	DumpType      DumpType  `json:"-"`                            // 内部字段：自动触发传 auto，为空视为 manual
	OccurredAt    time.Time `json:"-"`                            // 内部字段：OOM 发生时间
}

// TriggerDumpResponse 手动触发dump响应
type TriggerDumpResponse struct {
	DumpID      string `json:"dump_id"`      // dump ID
	Status      string `json:"status"`       // 状态
	Message     string `json:"message"`      // 消息
	DownloadURL string `json:"download_url"` // 下载URL（完成后）
}

// DumpCallbackRequest Sidecar回调请求
type DumpCallbackRequest struct {
	Cluster     string `json:"cluster,omitempty"` // 集群名称
	Namespace   string `json:"namespace"`         // 命名空间
	PodName     string `json:"pod_name"`          // Pod名称
	ServiceName string `json:"service_name"`      // 服务名称
	FileName    string `json:"file_name"`         // 文件名
	ObjectName  string `json:"object_name"`       // MinIO对象名
	FileSize    int64  `json:"file_size"`         // 文件大小
	DumpType    string `json:"dump_type"`         // dump类型: auto/manual
	Timestamp   int64  `json:"timestamp"`         // 时间戳
}

// ListDumpsRequest 列出dumps请求
type ListDumpsRequest struct {
	Cluster     string `form:"cluster"`      // 集群名称
	Namespace   string `form:"namespace"`    // 命名空间（可选）
	ServiceName string `form:"service_name"` // 服务名称（可选）
	PodName     string `form:"pod_name"`     // Pod名称（可选）
	DumpType    string `form:"dump_type"`    // dump类型（可选）
	Page        int    `form:"page"`         // 页码
	PageSize    int    `form:"page_size"`    // 每页数量
}

// ListDumpsResponse 列出dumps响应
type ListDumpsResponse struct {
	Total int            `json:"total"` // 总数
	Items []DumpFileInfo `json:"items"` // dump列表
}

// DumpFileInfo dump文件信息（与MinIO服务中的定义保持一致）
type DumpFileInfo struct {
	ObjectName   string    `json:"object_name"`   // MinIO中的对象名
	FileName     string    `json:"file_name"`     // 原始文件名
	Size         int64     `json:"size"`          // 文件大小（字节）
	LastModified time.Time `json:"last_modified"` // 最后修改时间
	Namespace    string    `json:"namespace"`     // 命名空间
	PodName      string    `json:"pod_name"`      // Pod名称
	ServiceName  string    `json:"service_name"`  // 服务名称
	DownloadURL  string    `json:"download_url"`  // 预签名下载URL
	DumpType     string    `json:"dump_type"`     // dump类型
}

// OOMEventInfo OOM事件信息
type OOMEventInfo struct {
	Cluster     string    `json:"cluster"`      // 集群名称
	Namespace   string    `json:"namespace"`    // 命名空间
	PodName     string    `json:"pod_name"`     // Pod名称
	ServiceName string    `json:"service_name"` // 服务名称
	NodeName    string    `json:"node_name"`    // 节点名称
	Version     string    `json:"version"`      // 版本
	Time        time.Time `json:"time"`         // 事件时间
}

// DumpConfigResponse dump配置响应
type DumpConfigResponse struct {
	MinIOEndpoint         string `json:"minio_endpoint"`                    // S3 对象存储地址
	MinIOExternalEndpoint string `json:"minio_external_endpoint,omitempty"` // 外部预签名下载访问地址（可选）
	BucketName            string `json:"bucket_name"`                       // 存储桶名称
	DumpPath              string `json:"dump_path"`                         // 容器内dump路径
	EnableAutoUpload      bool   `json:"enable_auto_upload"`                // 是否启用自动上传
	EnableNotification    bool   `json:"enable_notification"`               // 是否启用告警通知
	RetentionDays            int    `json:"retention_days"`             // dump文件保留天数
	IsConfigured             bool   `json:"is_configured"`              // 对象存储是否已配置
	PresignedDownloadEnabled bool   `json:"presigned_download_enabled"` // 是否支持集群外可访问的预签名直链下载
}

// UpdateDumpConfigRequest 更新dump配置请求
type UpdateDumpConfigRequest struct {
	MinIOEndpoint         string  `json:"minio_endpoint"`
	MinIOExternalEndpoint *string `json:"minio_external_endpoint,omitempty"`
	MinIOAccessKey        string  `json:"minio_access_key"`
	MinIOSecretKey        string  `json:"minio_secret_key"`
	MinIORegion           *string `json:"minio_region,omitempty"`
	BucketName            string  `json:"bucket_name"`
	UseSSL                bool    `json:"use_ssl"`
	DumpPath              string  `json:"dump_path"`
	EnableAutoUpload      bool    `json:"enable_auto_upload"`
	EnableNotification    bool    `json:"enable_notification"`
	RetentionDays         int     `json:"retention_days"`
}

// WithoutDownloadURL 复制一份并清空预签名下载链接（只读账号、AI 工具不下发链接；不改动内存中共享的记录）
func (r *DumpRecord) WithoutDownloadURL() *DumpRecord {
	c := *r
	c.DownloadURL = ""
	return &c
}
