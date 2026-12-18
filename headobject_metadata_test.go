package headobject_test

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	"github.com/aws/aws-sdk-go-v2/service/sfn/types"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	awsemulator "github.com/testcontainers/testcontainers-go/modules/aws"
)

type policyDocument struct {
	Version   string
	Statement []policyStatement
}

type policyStatement struct {
	Effect    string
	Action    string
	Principal map[string]string `json:",omitempty"`
	Resource  string            `json:",omitempty"`
}

type headObjectTask struct {
	Type       string
	Resource   string
	Parameters struct{ Bucket, Key string }
	ResultPath string
	End        bool
}

func TestHeadObjectPreservesUserMetadata(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	config := emulatorConfig(t, ctx)
	objects := s3.NewFromConfig(config, func(options *s3.Options) { options.UsePathStyle = true })

	const bucket, key = "headobject-metadata-repro", "test.json"
	metadata := map[string]string{"correlation-id": "repro-123"}
	_, err := objects.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)})
	require.NoError(t, err)
	_, err = objects.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key), Body: strings.NewReader("{}"),
		ContentType: aws.String("application/json"), Metadata: metadata,
	})
	require.NoError(t, err)
	direct, err := objects.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key),
	})
	require.NoError(t, err)
	require.Equal(t, metadata, direct.Metadata, "direct S3 HeadObject metadata")

	roleARN := createWorkflowRole(t, ctx, iam.NewFromConfig(config), bucket, key)
	outputJSON := runHeadObjectTask(t, ctx, sfn.NewFromConfig(config), roleARN, bucket, key)
	var output struct {
		Head struct{ Metadata map[string]string }
	}
	require.NoError(t, json.Unmarshal([]byte(outputJSON), &output))
	require.Equal(t, direct.Metadata, output.Head.Metadata,
		"Step Functions HeadObject output: %s", outputJSON)
}

func emulatorConfig(t *testing.T, ctx context.Context) aws.Config {
	t.Helper()

	emulator, err := awsemulator.Run(ctx, "",
		awsemulator.WithDisableTelemetry(),
		testcontainers.WithDockerfile(testcontainers.FromDockerfile{
			Context:   ".",
			BuildArgs: map[string]*string{"TARGETARCH": aws.String(runtime.GOARCH)},
		}),
	)
	testcontainers.CleanupContainer(t, emulator)
	require.NoError(t, err)

	endpoint, err := emulator.EndpointURL(ctx)
	require.NoError(t, err)
	keys, err := emulator.Credentials(ctx)
	require.NoError(t, err)
	tlsConfig, err := emulator.TLSConfig(ctx)
	require.NoError(t, err)

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	t.Cleanup(transport.CloseIdleConnections)
	return aws.Config{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(endpoint),
		Credentials:  credentials.NewStaticCredentialsProvider(keys.AccessKeyID, keys.SecretAccessKey, ""),
		HTTPClient:   &http.Client{Transport: transport, Timeout: 10 * time.Second},
	}
}

func createWorkflowRole(t *testing.T, ctx context.Context, roles *iam.Client, bucket, key string) string {
	t.Helper()

	trustPolicy, err := json.Marshal(policyDocument{
		Version: "2012-10-17",
		Statement: []policyStatement{{
			Effect: "Allow", Action: "sts:AssumeRole",
			Principal: map[string]string{"Service": "states.amazonaws.com"},
		}},
	})
	require.NoError(t, err)
	role, err := roles.CreateRole(ctx, &iam.CreateRoleInput{
		RoleName: aws.String(bucket), AssumeRolePolicyDocument: aws.String(string(trustPolicy)),
	})
	require.NoError(t, err)

	objectARN := arn.ARN{Partition: "aws", Service: "s3", Resource: bucket + "/" + key}
	readPolicy, err := json.Marshal(policyDocument{
		Version: "2012-10-17",
		Statement: []policyStatement{{
			Effect: "Allow", Action: "s3:GetObject", Resource: objectARN.String(),
		}},
	})
	require.NoError(t, err)
	_, err = roles.PutRolePolicy(ctx, &iam.PutRolePolicyInput{
		RoleName: aws.String(bucket), PolicyName: aws.String("read-object"),
		PolicyDocument: aws.String(string(readPolicy)),
	})
	require.NoError(t, err)

	return aws.ToString(role.Role.Arn)
}

func runHeadObjectTask(t *testing.T, ctx context.Context, workflows *sfn.Client, roleARN, bucket, key string) string {
	t.Helper()

	task := headObjectTask{
		Type: "Task", Resource: "arn:aws:states:::aws-sdk:s3:headObject", ResultPath: "$.head", End: true,
	}
	task.Parameters.Bucket = bucket
	task.Parameters.Key = key
	definition, err := json.Marshal(struct {
		StartAt string
		States  map[string]headObjectTask
	}{
		StartAt: "Head", States: map[string]headObjectTask{"Head": task},
	})
	require.NoError(t, err)
	machine, err := workflows.CreateStateMachine(ctx, &sfn.CreateStateMachineInput{
		Name: aws.String(bucket), RoleArn: aws.String(roleARN), Type: types.StateMachineTypeStandard,
		Definition: aws.String(string(definition)),
	})
	require.NoError(t, err)
	started, err := workflows.StartExecution(ctx, &sfn.StartExecutionInput{
		StateMachineArn: machine.StateMachineArn, Input: aws.String("{}"),
	})
	require.NoError(t, err)

	var execution *sfn.DescribeExecutionOutput
	waitContext, stopWaiting := context.WithTimeout(ctx, 30*time.Second)
	defer stopWaiting()
	require.Eventually(t, func() bool {
		execution, err = workflows.DescribeExecution(waitContext, &sfn.DescribeExecutionInput{
			ExecutionArn: started.ExecutionArn,
		})
		return err != nil || execution.Status != types.ExecutionStatusRunning
	}, 30*time.Second, 250*time.Millisecond, "wait for workflow to finish")
	require.NoError(t, err)
	require.Equal(t, types.ExecutionStatusSucceeded, execution.Status,
		"workflow failed: %s %s", aws.ToString(execution.Error), aws.ToString(execution.Cause))

	return aws.ToString(execution.Output)
}
