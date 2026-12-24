package version

var (
	// BuildTime is a time label of the moment when the binary was built
	BuildTime = "unset"

	// Commit is a last commit hash at the moment when the binary was built
	Commit = "unset"

	// Release is a semantic version of current build
	Release = "unset"

	// ProductName is the product name of the artifact. It is also the default name of the k8s
	// objects (Deployment/Service) when the deployment sets no --instance-name/INSTANCE_NAME.
	// It is overridden at build time, like the other fields:
	//   -ldflags "-X github.com/kretto-io/kretto/version.ProductName=kretto"
	ProductName = "kretto"
)
