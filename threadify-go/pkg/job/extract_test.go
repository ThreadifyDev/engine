package job

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestJobDeclarationsFromCallback(t *testing.T) {
	source := `import { job } from "@threadify/jobs";
    const sample = 'ctx.step("quoted")';
    const run = async (jobCtx: JobContext) => {
        const {step: record, fused: execute}=jobCtx;
        const name="reserve";
        await record<{ok:boolean}>(name, async () => {
            const op = "stock.reserve";
            await execute(op);
            return {ok:true}
        });
        // jobCtx.step("comment")
        const unrelated={step(){},fused(){}};
        unrelated.step("other");unrelated.fused("other");
        [unrelated].forEach(jobCtx=>jobCtx.step("shadow"));
        await jobCtx["step"]("confirm", async()=>jobCtx.fused("stock.confirm"));
        await jobCtx.step("confirm");
        await jobCtx.step("prefix_" + jobCtx.input.id);
    };
    export default job("checkout",{run});`
	require.Equal(t, []string{"reserve", "confirm"}, ExtractDeclaredSteps(source))
	require.Equal(t, []string{"stock.reserve", "stock.confirm"}, ExtractDeclaredFusedOps(source))
}

func TestCompiledJobGraph(t *testing.T) {
	code := `
        configure("ignore", {run(ctx){ctx.step("wrong")}});
        var import_jobs=require("@threadify/jobs");
        var run=async ({step,fused})=>step("notify",async()=>fused("email.send"));
        var task=(0, import_jobs.job)("orders",{run});
    `
	steps, ops := declarations(jobCallback(code))
	require.Equal(t, []string{"notify"}, steps)
	require.Equal(t, []string{"email.send"}, ops)
	require.Equal(t, ops, GraphFusedOps(code, ""))
	require.Equal(t, ops, GraphFusedOps("", code))
	require.Equal(t, []string{"notify"}, ExtractDeclaredSteps(`ctx.step<Result>("notify", handler)`))
}

func TestStepsInReferencedHelper(t *testing.T) {
	src := `const {job}=require("@threadify/jobs");
    async function record(c){await c.step("send",async()=>c.fused("mail.send"))}
    async function unused(c){await c.step("fake",handler)}
    module.exports=job("confirm",{run(ctx){return record(ctx)}});`
	steps, ops := declarations(jobCallback(src))
	require.Equal(t, []string{"send"}, steps)
	require.Equal(t, []string{"mail.send"}, ops)
}
