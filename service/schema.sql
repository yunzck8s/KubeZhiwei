-- 人工干预任务表
-- 用于存储需要人工审核的 Dify 工作流任务
-- 
-- 功能说明：
-- 1. 存储工作流暂停时的审核数据
-- 2. 记录人工审核结果
-- 3. 支持审核状态跟踪（pending/approved/rejected）
--
-- 使用场景：
-- - Dify 工作流需要人工审核时，调用暂停接口创建记录
-- - 人工审核完成后，调用恢复接口更新记录
-- - 通过 WebSocket 通知 Dify 继续执行
--
-- 注意事项：
-- - workflow_id 作为主键，每个工作流执行只能有一条记录
-- - data_to_review 存储需要审核的原始数据（JSONB格式）
-- - result_data 存储审核结果数据（JSONB格式）
-- - 状态只能是: pending(待审核)、approved(已批准)、rejected(已拒绝)

CREATE TABLE IF NOT EXISTS manual_tasks (
    workflow_id VARCHAR(255) PRIMARY KEY,
    status VARCHAR(50) NOT NULL DEFAULT 'pending',
    data_to_review JSONB,
    result_data JSONB,
    created_at TIMESTAMPTZ DEFAULT NOW(),
    updated_at TIMESTAMPTZ DEFAULT NOW()
);

-- 创建索引以提高查询性能
CREATE INDEX IF NOT EXISTS idx_manual_tasks_status ON manual_tasks(status);
CREATE INDEX IF NOT EXISTS idx_manual_tasks_created_at ON manual_tasks(created_at DESC);

-- 添加表注释
COMMENT ON TABLE manual_tasks IS 'Dify工作流人工干预任务表，存储需要人工审核的工作流任务';
COMMENT ON COLUMN manual_tasks.workflow_id IS 'Dify工作流执行ID，作为唯一标识';
COMMENT ON COLUMN manual_tasks.status IS '任务状态：pending(待审核)、approved(已批准)、rejected(已拒绝)';
COMMENT ON COLUMN manual_tasks.data_to_review IS '需要人工审核的数据，以JSON格式存储';
COMMENT ON COLUMN manual_tasks.result_data IS '人工审核结果数据，以JSON格式存储';
COMMENT ON COLUMN manual_tasks.created_at IS '任务创建时间（即工作流暂停时间）';
COMMENT ON COLUMN manual_tasks.updated_at IS '任务最后更新时间（即审核完成时间）';
