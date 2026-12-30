pipeline {
    agent any

    environment {
        DEPLOY_DIR = '/opt/services/notifications'
        BINARY_NAME = 'byz-notifications'
        SUPERVISOR_PROGRAM = 'notifications'
    }

    stages {
        stage('Test') {
            steps {
                sh '''
                    set -e
                    go version
                    go vet ./...
                    go test -race ./...
                '''
            }
        }

        stage('Build') {
            steps {
                sh '''
                    set -e
                    CGO_ENABLED=0 go build -o "${BINARY_NAME}" .
                    test -x "./${BINARY_NAME}"
                '''
            }
        }

        stage('Deploy') {
            steps {
                sh '''
                    set -e
                    sudo mkdir -p "${DEPLOY_DIR}"
                    sudo supervisorctl stop "${SUPERVISOR_PROGRAM}" || true
                    sudo cp "./${BINARY_NAME}" "${DEPLOY_DIR}/${BINARY_NAME}"
                    sudo chmod 755 "${DEPLOY_DIR}/${BINARY_NAME}"
                    sudo chown root:root "${DEPLOY_DIR}/${BINARY_NAME}"
                    if [ -f ./start.sh ]; then
                        sudo cp ./start.sh "${DEPLOY_DIR}/start.sh"
                        sudo chmod 755 "${DEPLOY_DIR}/start.sh"
                        sudo chown root:root "${DEPLOY_DIR}/start.sh"
                    fi
                    sudo supervisorctl reread
                    sudo supervisorctl update "${SUPERVISOR_PROGRAM}" || true
                    sudo supervisorctl start "${SUPERVISOR_PROGRAM}" || sudo supervisorctl restart "${SUPERVISOR_PROGRAM}"
                    sleep 3
                    sudo supervisorctl status "${SUPERVISOR_PROGRAM}" || true
                    curl -sf "http://127.0.0.1:8081/readyz"
                '''
            }
        }
    }

    post {
        success {
            echo 'byz-notifications deployed (Go notifications service)'
        }
        failure {
            echo 'Build or deploy failed. Ensure Go is on PATH and sudoers allow deploy.'
        }
    }
}
